package app

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/imranbru99/slashy-ai-alternative-source-code/internal/action"
	"github.com/imranbru99/slashy-ai-alternative-source-code/internal/platform"
)

// An incoming event starts a command as a proposal of the person who made the address. The
// line of the command has places such as {event.order.id}. They are filled once with plain
// values, so text in an event is a value and never a part of the command.

const (
	hookSkew = 5 * 60
	maxEvent = 256 << 10
)

var (
	eventRe    = regexp.MustCompile(`\{event\.([A-Za-z0-9_\-.]{1,200})\}`)
	deliveryRe = regexp.MustCompile(`^[A-Za-z0-9_\-:.]{8,100}$`)
)

func signEvent(secret string, at int64, body []byte) string {
	m := hmac.New(sha256.New, []byte(secret))
	fmt.Fprintf(m, "%d.", at)
	m.Write(body)
	return hex.EncodeToString(m.Sum(nil))
}

// goodSign checks a header such as t=1767225600,v1=hex.
func goodSign(secret, header string, body []byte, now int64) bool {
	at, ok := int64(0), false
	for _, p := range strings.Split(platform.Trunc(1000, header), ",") {
		k, v, _ := strings.Cut(strings.TrimSpace(p), "=")
		switch k {
		case "t":
			at, _ = strconv.ParseInt(v, 10, 64)
		case "v1":
			ok = ok || at > 0 && hmac.Equal([]byte(v), []byte(signEvent(secret, at, body)))
		}
	}
	return ok && at >= now-hookSkew && at <= now+hookSkew
}

func (s *service) hookRoutes() {
	a := s.a
	say := func(w http.ResponseWriter, code int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(v)
	}
	a.Mux.HandleFunc("POST /webhooks/in/{token}", func(w http.ResponseWriter, r *http.Request) {
		token := r.PathValue("token")
		h, err := a.DB.One("SELECT * FROM hooks WHERE token=?", token)
		if err != nil || h == nil {
			say(w, 404, Row{"error": "not found"})
			return
		}
		if !a.Allow(fmt.Sprintf("hook:%d", h.I("id")), 60, time.Minute) {
			say(w, 429, Row{"error": "too many events in one minute"})
			return
		}
		body, err := io.ReadAll(io.LimitReader(r.Body, maxEvent+1))
		if err != nil || len(body) > maxEvent {
			say(w, 413, Row{"error": "an event can have 256 KB"})
			return
		}
		if !goodSign(a.Open(h.S("secret")), r.Header.Get("X-Countersign-Signature"), body, platform.Now()) {
			say(w, 401, Row{"error": "the signature is missing, wrong or too old"})
			return
		}
		if h.S("status") != "on" {
			say(w, 409, Row{"error": "this address is switched off"})
			return
		}
		id := r.Header.Get("X-Countersign-Delivery")
		if !deliveryRe.MatchString(id) {
			say(w, 400, Row{"error": "the header X-Countersign-Delivery needs an identifier of 8 to 100 letters, digits, _ - : or ."})
			return
		}
		v, err := action.Decode(body)
		if err != nil {
			say(w, 400, Row{"error": "the body is not JSON"})
			return
		}
		p, ok := s.member(h.I("workspace_id"), h.I("user_id"), "event", h.S("name"))
		if !ok || !p.can("editor") {
			_, _ = a.DB.Run("UPDATE hooks SET status='off', note='Switched off: the person who made it left or lost the role.' WHERE id=?", h.I("id"))
			s.tell(h.I("workspace_id"), 0, "An incoming address was switched off: "+h.S("name"), "/app/incoming")
			say(w, 409, Row{"error": "this address is switched off"})
			return
		}
		if n, err := a.DB.Changed("INSERT INTO hook_seen(hook_id,delivery,created_at) VALUES(?,?,?) ON CONFLICT DO NOTHING", h.I("id"), id, platform.Now()); err != nil {
			say(w, 500, Row{"error": "internal error"})
			return
		} else if n == 0 {
			say(w, 200, Row{"status": "seen before"})
			return
		}
		text, to, ok := s.carry(p, h.S("line"), func(t string) (string, error) { return fillEvent(t, v) })
		_, _ = a.DB.Run("UPDATE hooks SET note=?, last_at=? WHERE id=?", platform.Trunc(400, text), platform.Now(), h.I("id"))
		_, _ = a.DB.Run("UPDATE hook_seen SET result=? WHERE hook_id=? AND delivery=?", platform.Trunc(400, text), h.I("id"), id)
		if !ok {
			a.Notify(p.uid, "An event did not work: "+h.S("name"), "/app/incoming")
			say(w, 422, Row{"error": "the event was read, but no command could be started with it"})
			return
		}
		s.said(p, to)
		say(w, 202, Row{"status": "taken"})
	})
	page := func(c *ctx, rec Row, why string) error {
		list, err := a.DB.All("SELECT h.*, u.name AS person FROM hooks h JOIN users u ON u.id=h.user_id WHERE h.workspace_id=? AND (h.user_id=? OR ?) ORDER BY h.name", c.WSID(), c.UID(), c.Can("manager"))
		if err != nil {
			return err
		}
		for _, r := range list {
			r["secret"], r["address"] = "", a.Cfg.BaseURL+"/webhooks/in/"+r.S("token")
		}
		return c.Render("incoming", Row{"Title": "Incoming events", "List": list, "Rec": rec, "Why": why})
	}
	a.Member("GET /app/incoming", "editor", func(c *ctx) error { return page(c, Row{}, "") })
	a.Member("POST /app/incoming", "editor", func(c *ctx) error {
		rec := Row{"name": platform.Trunc(60, c.F("name")), "line": platform.Trunc(1000, c.F("line"))}
		if rec.S("name") == "" {
			return page(c, rec, "Give the address a name.")
		}
		if a.DB.Int("SELECT COUNT(*) FROM hooks WHERE workspace_id=?", c.WSID()) >= 100 {
			return page(c, rec, "A workspace can have up to 100 addresses.")
		}
		_, t, err := s.fixedLine(who(c, "person"), rec.S("line"), true)
		if errors.Is(err, platform.ErrForbidden) {
			return err
		}
		if err != nil {
			return page(c, rec, err.Error())
		}
		if t.cmd != nil && !t.cmd.B("change") {
			return page(c, rec, "/"+t.cmd.S("word")+" only reads. An event is for a command that changes something, or for a chain.")
		}
		if strings.ContainsAny(eventRe.ReplaceAllString(rec.S("line"), ""), "{}") {
			return page(c, rec, "A place looks like {event.order.id}.")
		}
		secret := "whk_" + platform.Token(24)
		id, err := a.DB.Insert("hooks", Row{"workspace_id": c.WSID(), "user_id": c.UID(), "name": rec.S("name"), "token": platform.Token(16), "secret": a.Seal(secret), "line": rec.S("line"), "created_at": platform.Now()})
		if err != nil {
			return err
		}
		h, err := a.DB.One("SELECT * FROM hooks WHERE id=?", id)
		if err != nil {
			return err
		}
		c.Audit("incoming.add", rec.S("name"))
		// the secret is shown this one time
		return c.Render("incoming_new", Row{"Title": "Incoming events", "Rec": h, "Secret": secret, "Address": a.Cfg.BaseURL + "/webhooks/in/" + h.S("token")})
	})
	mine := func(c *ctx) (Row, error) {
		r, err := a.Record("hooks", c.WSID(), c.ID("id"))
		if err == nil && r.I("user_id") != c.UID() && !c.Can("manager") {
			err = platform.ErrNotFound
		}
		return r, err
	}
	a.Member("POST /app/incoming/{id}/switch", "editor", func(c *ctx) error {
		r, err := mine(c)
		if err != nil {
			return err
		}
		to := "on"
		if r.S("status") == "on" {
			to = "off"
		}
		_, err = a.DB.Run("UPDATE hooks SET status=?, note='' WHERE id=?", to, r.I("id"))
		return errors.Join(err, c.Go("/app/incoming", "The address is switched "+to+"."))
	})
	a.Member("POST /app/incoming/{id}/delete", "editor", func(c *ctx) error {
		r, err := mine(c)
		if err != nil {
			return err
		}
		_, err = a.DB.Run("DELETE FROM hooks WHERE id=?", r.I("id"))
		return errors.Join(err, c.Go("/app/incoming", "The address is deleted."))
	})
}

// fillEvent puts plain values of an event into the places of a template, once.
func fillEvent(t string, event any) (string, error) {
	var bad error
	out := eventRe.ReplaceAllStringFunc(t, func(m string) string {
		name := m[len("{event.") : len(m)-1]
		v, _ := action.Pick(event, name)
		s, ok := action.Scalar(v)
		if !ok {
			bad = fail("The event has no single value “%s”.", platform.Trunc(60, name))
		}
		return s
	})
	return out, bad
}
