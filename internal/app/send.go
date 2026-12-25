package app

import (
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"strings"
	"sync/atomic"
	"time"

	"github.com/imranbru99/slashy-ai-alternative-source-code/internal/action"
	"github.com/imranbru99/slashy-ai-alternative-source-code/internal/agent"
)

const (
	patience  = 25 * time.Second // for one command with everything around it
	maxAnswer = 1 << 20
)

// outcome is what is known after a request.
type outcome struct {
	state  string // done, failed, unknown, void
	text   string
	code   int
	millis int64
	answer any    // when it was JSON
	plain  string // when it was something else
}

// client makes connections that are checked at the moment of connecting, so a name that
// points somewhere else a second later gains nothing. Every request has a connection of
// its own: a connection that is used again could make the library send a request twice.
func (s *service) client(conn Row) *http.Client {
	if conn.S("kind") == "practice" {
		return &http.Client{Transport: practiceRoad{s, conn.I("workspace_id")}, CheckRedirect: stay}
	}
	c := agent.Client(s.a.Cfg.AllowPrivateNet, 20*time.Second)
	t := c.Transport.(*http.Transport)
	t.DisableKeepAlives, t.ForceAttemptHTTP2, t.TLSNextProto = true, false, map[string]func(string, *tls.Conn) http.RoundTripper{}
	t.MaxResponseHeaderBytes, t.ResponseHeaderTimeout = 64<<10, 18*time.Second
	c.CheckRedirect = stay
	return c
}

func stay(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

// signIn returns the header that proves who we are. Secrets only go to the host they were saved for.
func (s *service) signIn(c context.Context, conn Row) (string, string, error) {
	kind := conn.S("auth")
	if kind == "none" {
		return "", "", nil
	}
	secret := s.a.Open(conn.S("secret"))
	if secret == "" {
		return "", "", fail("The secret for signing in is missing. A manager can add it in the connection.")
	}
	home := conn.S("base")
	if kind == "oauth" {
		home = conn.S("token_url")
	}
	if action.Host(home) != conn.S("secret_host") {
		return "", "", fail("The secret belongs to another address. A manager has to enter it again.")
	}
	switch kind {
	case "bearer":
		return "Authorization", "Bearer " + secret, nil
	case "basic":
		return "Authorization", "Basic " + base64.StdEncoding.EncodeToString([]byte(conn.S("auth_user")+":"+secret)), nil
	case "header":
		return conn.S("auth_name"), secret, nil
	case "oauth":
		t, err := s.token(c, conn, secret)
		return "Authorization", "Bearer " + t, err
	}
	return "", "", fail("The way of signing in is unknown.")
}

func tokenKey(conn Row) string { return fmt.Sprint(conn.I("id"), "/", conn.I("rev")) }

// token asks for an access token with the client credentials, or uses the one it has.
func (s *service) token(c context.Context, conn Row, secret string) (string, error) {
	if t, ok := s.tokens.get(tokenKey(conn)); ok {
		return t.(string), nil
	}
	form := url.Values{"grant_type": {"client_credentials"}}
	if sc := conn.S("scope"); sc != "" {
		form.Set("scope", sc)
	}
	rq, err := http.NewRequestWithContext(c, "POST", conn.S("token_url"), strings.NewReader(form.Encode()))
	if err != nil {
		return "", fail("The address for tokens cannot be used.")
	}
	rq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rq.Header.Set("Accept", "application/json")
	rq.SetBasicAuth(url.QueryEscape(conn.S("auth_user")), url.QueryEscape(secret))
	rs, err := s.client(Row{"kind": "outside"}).Do(rq)
	if err != nil {
		return "", fail("No access token: %s", trouble(err))
	}
	defer rs.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(rs.Body, 64<<10))
	if rs.StatusCode != 200 { // the answer may repeat our credentials, so it is neither shown nor logged
		return "", fail("No access token: the address for tokens answered with %d.", rs.StatusCode)
	}
	v, err := action.Decode(b)
	m, _ := v.(map[string]any)
	t, _ := m["access_token"].(string)
	if err != nil || t == "" || strings.ContainsFunc(t, func(r rune) bool { return r <= ' ' || r > 126 }) {
		return "", fail("No access token: the answer could not be read.")
	}
	life, _ := action.Micros(action.Text(m["expires_in"]))
	if d := time.Duration(life/1e6)*time.Second - 30*time.Second; d > 0 {
		s.tokens.put(tokenKey(conn), t, min(d, time.Hour))
	}
	return t, nil
}

// secretsOf lists everything that must never show up in an answer or a message.
func (s *service) secretsOf(conn Row) []string {
	secret := s.a.Open(conn.S("secret"))
	if secret == "" {
		return nil
	}
	out := []string{base64.StdEncoding.EncodeToString([]byte(conn.S("auth_user") + ":" + secret)), secret, url.QueryEscape(secret)}
	if t, ok := s.tokens.get(tokenKey(conn)); ok {
		out = append(out, t.(string))
	}
	return out
}

func trouble(err error) string {
	var op *net.OpError
	var dns *net.DNSError
	var cert *tls.CertificateVerificationError
	var u *url.Error
	if errors.As(err, &u) { // without the address, which could contain any word
		err = u.Err
	}
	switch {
	case errors.As(err, &dns):
		return "the name of the server was not found."
	case strings.Contains(err.Error(), "private"):
		return "the address is private, and this server does not connect to private addresses."
	case errors.As(err, &cert):
		return "the certificate of the server is not valid."
	case errors.Is(err, context.DeadlineExceeded) || strings.Contains(err.Error(), "imeout"):
		return "the server did not answer in time."
	case errors.As(err, &op) && op.Op == "dial":
		return "the server does not accept connections."
	}
	return "the connection broke."
}

// send does one slip. A change goes out once. Reading may be tried three times.
func (s *service) send(c context.Context, conn, sl Row) outcome {
	rq := fromJSON[action.Request](s.a.Open(sl.S("request")))
	if rq.URL == "" || action.Host(rq.URL) != action.Host(conn.S("base")) {
		return outcome{state: "failed", text: "The request does not fit the connection. Nothing was sent."}
	}
	name, value, err := s.signIn(c, conn)
	if err != nil {
		return outcome{state: "failed", text: err.Error() + " Nothing was sent."}
	}
	start := time.Now()
	var out outcome
	for try := 1; ; try++ {
		out = s.once(c, conn, rq, name, value, sl.B("change"))
		if out.code == 401 && conn.S("auth") == "oauth" {
			s.tokens.drop(tokenKey(conn))
			if !sl.B("change") && try == 1 {
				if name, value, err = s.signIn(c, conn); err == nil {
					continue
				}
			}
		}
		again := out.code == 0 || out.code == 429 || out.code >= 502 && out.code <= 504
		if sl.B("change") || out.state == "done" || !again || try == 3 || time.Since(start) > 8*time.Second {
			break
		}
		select {
		case <-c.Done():
		case <-time.After(time.Duration(try*try) * 250 * time.Millisecond):
		}
	}
	out.millis = time.Since(start).Milliseconds()
	return out
}

func (s *service) once(c context.Context, conn Row, rq action.Request, name, value string, change bool) outcome {
	var out atomic.Bool // whether anything may have left this server
	c = httptrace.WithClientTrace(c, &httptrace.ClientTrace{GotConn: func(httptrace.GotConnInfo) { out.Store(true) }})
	address, client := rq.URL, s.client(conn)
	for hop := 0; ; hop++ {
		r, err := http.NewRequestWithContext(c, rq.Method, address, strings.NewReader(rq.Body))
		if err != nil {
			return outcome{state: "failed", text: "The request cannot be built. Nothing was sent."}
		}
		if rq.Body == "" {
			r.Body, r.GetBody, r.ContentLength = http.NoBody, nil, 0
		}
		r.Header.Set("User-Agent", "Countersign")
		for _, h := range rq.Headers {
			r.Header.Set(h.Name, h.Value)
		}
		if name != "" {
			r.Header.Set(name, value)
		}
		rs, err := client.Do(r)
		if err != nil {
			why := trouble(err)
			if !change {
				return outcome{state: "failed", text: "Nothing could be read: " + why}
			}
			if out.Load() {
				return outcome{state: "unknown", text: "The request left this server, but no answer came: " + why + " It may or may not have been carried out. Please check in the other system. Nothing is sent again by itself."}
			}
			return outcome{state: "failed", text: "Nothing was sent: " + why}
		}
		if to := rs.Header.Get("Location"); rs.StatusCode >= 300 && rs.StatusCode < 400 && to != "" && !change {
			_ = rs.Body.Close()
			next, err := r.URL.Parse(to)
			if err != nil || hop == 3 || action.Host(next.String()) != action.Host(rq.URL) || next.User != nil {
				return outcome{state: "failed", code: rs.StatusCode, text: "The other system pointed to another address. It was not followed, so that your sign-in stays with the address of the connection."}
			}
			address = next.String()
			continue
		}
		defer rs.Body.Close()
		return read(rs, change)
	}
}

func read(rs *http.Response, change bool) outcome {
	o := outcome{code: rs.StatusCode}
	b, err := io.ReadAll(io.LimitReader(rs.Body, maxAnswer+1))
	tail := ""
	switch {
	case len(b) > maxAnswer:
		b, tail = nil, " The answer was larger than 1 MB and was not kept."
	case err != nil:
		b, tail = nil, " The answer broke off and was not kept."
	}
	kind, _, _ := mime.ParseMediaType(rs.Header.Get("Content-Type"))
	if len(b) > 0 {
		v, err := action.Decode(b)
		switch {
		case err == nil:
			o.answer = v
		case strings.HasSuffix(kind, "json"):
			tail = " The answer says that it is JSON, but it cannot be read as such."
			o.plain = string(b)
		case strings.HasPrefix(kind, "text/") || kind == "":
			if strings.Contains(kind, "html") {
				b = []byte(agent.Text(string(b[:min(len(b), 200<<10)])))
			}
			o.plain = string(b)
		default:
			tail = " The answer is a file of the kind " + action.Plain(kind, 60) + " and was not kept."
		}
	}
	c := rs.StatusCode
	switch {
	case c >= 200 && c < 300:
		o.state, o.text = "done", fmt.Sprintf("Answered with %d.", c)
		if !change && len(b) == 0 && tail != "" {
			o.state = "failed"
		}
	case !change:
		o.state, o.text = "failed", fmt.Sprintf("The other system answered with %d.", c)
	case c >= 300 && c < 400:
		o.state, o.text = "unknown", fmt.Sprintf("The other system answered with %d and pointed to another address. Nothing was sent there. Whether the request was carried out is not certain. Please check.", c)
	case c >= 500 || c == 408:
		o.state, o.text = "unknown", fmt.Sprintf("The other system answered with %d, an error of its own. It may have carried out all of the request, a part or nothing. Please check. Nothing is sent again by itself.", c)
	default:
		o.state, o.text = "failed", fmt.Sprintf("The other system refused the request with %d.", c)
	}
	o.text += tail
	return o
}

// resolve turns what a person wrote into values of the other system: Osei becomes C-104.
// Names holds the words for each value, for the page that shows the request.
func (s *service) resolve(p person, shape action.Command, given map[string]string) (map[string]string, map[string]string, error) {
	out, names, bad := map[string]string{}, map[string]string{}, wrong{}
	for k, v := range given {
		out[k] = v
	}
	for _, f := range shape.Fields {
		v := strings.TrimSpace(out[f.Name])
		if v == "" {
			v = f.Default
		}
		if f.Lookup.Word == "" || v == "" || f.Fixed {
			continue
		}
		cs, err := s.choices(p, f, false)
		if err != nil {
			bad[f.Name] = err.Error()
			continue
		}
		c, err := action.Match(cs, v)
		if err != nil { // perhaps it is newer than the list that was kept
			if fresh, again := s.choices(p, f, true); again == nil {
				c, err = action.Match(fresh, v)
			}
		}
		if err != nil {
			bad[f.Name] = err.Error()
			continue
		}
		out[f.Name], names[f.Name] = c.Value, c.Label
	}
	if len(bad) > 0 {
		return nil, nil, bad
	}
	return out, names, nil
}

// choices asks the other system for the values of a field and keeps them for a minute.
func (s *service) choices(p person, f action.Field, fresh bool) ([]action.Choice, error) {
	cmd, conn, err := s.command(p.ws.I("id"), f.Lookup.Word)
	if err != nil || cmd.B("change") {
		return nil, fail("The choices come from /%s, and this command is not available for reading.", f.Lookup.Word)
	}
	if cmd.S("status") != "on" || conn.S("status") != "active" {
		return nil, fail("The choices come from /%s, which is switched off.", f.Lookup.Word)
	}
	key := toJSON([]any{conn.I("id"), cmd.I("id"), cmd.I("rev"), conn.I("rev"), f.Lookup})
	if v, ok := s.looks.get(key); ok && !fresh {
		return v.([]action.Choice), nil
	}
	if !s.a.Allow(fmt.Sprintf("look:%d", p.ws.I("id")), 120, time.Minute) {
		return nil, fail("Too many lookups in one minute. Wait a moment.")
	}
	shape := shapeOf(cmd)
	values, miss := action.Fill(shape.Fields, nil, time.Now().In(p.zone))
	if len(miss) > 0 {
		return nil, fail("The choices come from /%s, which needs values itself.", f.Lookup.Word)
	}
	rq, err := shape.Build(conn.S("base"), values, "", false)
	if err != nil {
		return nil, told(err)
	}
	c, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	o := s.send(c, conn, Row{"request": s.a.Seal(toJSON(rq)), "change": int64(0)})
	if o.state != "done" {
		return nil, fail("The choices could not be looked up. %s", o.text)
	}
	g, ok := action.Table(action.Cover(o.answer, nil, s.secretsOf(conn)), cmd.S("answer_rows"), []action.Column{{Path: f.Lookup.Value}, {Path: f.Lookup.Label}})
	if !ok {
		return nil, fail("The answer of /%s has no list of choices.", f.Lookup.Word)
	}
	cs := []action.Choice{}
	for _, r := range g.Rows {
		if r[0] != "" && r[0] != action.Covered {
			if r[1] == "" {
				r[1] = r[0]
			}
			cs = append(cs, action.Choice{Value: r[0], Label: action.Plain(r[1], 120)})
		}
	}
	s.looks.put(key, cs, time.Minute)
	return cs, nil
}
