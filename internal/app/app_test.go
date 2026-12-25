package app

import (
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/imranbru99/slashy-ai-alternative-source-code/internal/action"
	"github.com/imranbru99/slashy-ai-alternative-source-code/internal/platform"
	"github.com/imranbru99/slashy-ai-alternative-source-code/web"
)

const secret = "very+secret/key 7"

type bench struct {
	*testing.T
	s          *service
	ws, conn   int64
	owner, two person
	dir        string
}

// setup builds the application with one workspace, two managers and a connection to base.
func setup(t *testing.T, base string, private bool) *bench {
	t.Helper()
	dir := t.TempDir()
	a, err := platform.New(platform.Config{DataDir: dir, BaseURL: "http://127.0.0.1:1", Secret: strings.Repeat("k", 40), AllowPrivateNet: private}, Brand, web.FS)
	if err != nil {
		t.Fatal(err)
	}
	bg, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() { cancel(); time.Sleep(50 * time.Millisecond); _ = a.DB.Close() })
	if err := Setup(bg, a); err != nil {
		t.Fatal(err)
	}
	b := &bench{T: t, s: newService(a), dir: dir}
	u1, err := a.CreateUser("One", "one@example.com", "long enough 1", "")
	if err != nil {
		t.Fatal(err)
	}
	u2, _ := a.CreateUser("Two", "two@example.com", "long enough 1", "")
	if b.ws, err = a.CreateWorkspace("W", u1); err != nil {
		t.Fatal(err)
	}
	if err := a.AddMember(b.ws, u2, "manager"); err != nil {
		t.Fatal(err)
	}
	b.owner, _ = b.s.member(b.ws, u1, "person", "")
	b.two, _ = b.s.member(b.ws, u2, "person", "")
	b.conn = b.put("connections", Row{"workspace_id": b.ws, "name": "Out", "slug": "out", "base": base, "auth": "bearer", "secret": a.Seal(secret), "secret_host": action.Host(base), "status": "active", "created_by": b.owner.uid, "created_at": 1, "updated_at": 1})
	return b
}

func (b *bench) put(table string, r Row) int64 {
	b.Helper()
	id, err := b.s.a.DB.Insert(table, r)
	if err != nil {
		b.Fatal(err)
	}
	return id
}

func (b *bench) cmd(word, method string, risky bool, fields ...action.Field) Row {
	b.Helper()
	c := action.Command{Method: method, Path: "/" + word, Fields: fields}
	if method != "GET" {
		c.Body, c.Idem = "json", "Idempotency-Key"
	}
	b.put("commands", Row{"workspace_id": b.ws, "connection_id": b.conn, "word": word, "title": word, "change": b2i(method != "GET"), "risky": b2i(risky), "role": "viewer", "shape": toJSON(c), "amount_field": "amount", "created_by": b.owner.uid, "created_at": 1, "updated_at": 1})
	r, _, err := b.s.command(b.ws, word)
	if err != nil {
		b.Fatal(err)
	}
	return r
}

func (b *bench) propose(word string, given map[string]string) Row {
	b.Helper()
	cmd, conn, err := b.s.command(b.ws, word)
	if err != nil {
		b.Fatal(err)
	}
	id, err := b.s.propose(b.owner, cmd, conn, given, extra{})
	if err != nil {
		b.Fatal(err)
	}
	return b.get(id)
}

func (b *bench) get(id int64) Row {
	r, _ := b.s.a.DB.One("SELECT * FROM slips WHERE id=?", id)
	return r
}

func (b *bench) want(id int64, status string) Row {
	b.Helper()
	r := b.get(id)
	if r.S("status") != status {
		b.Fatalf("slip %d is %q, want %q: %s", id, r.S("status"), status, r.S("outcome"))
	}
	return r
}

func field(name, kind string) action.Field {
	return action.Field{Name: name, Label: name, In: "body", Wire: name, Type: kind}
}

func TestOneSending(t *testing.T) {
	var hits atomic.Int64
	out := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		time.Sleep(30 * time.Millisecond)
		fmt.Fprint(w, `{"id":"A-1"}`)
	}))
	defer out.Close()
	b := setup(t, out.URL, true)
	b.cmd("pay", "POST", false, field("amount", "number"))
	b.cmd("wipe", "POST", true)
	press := func(sl Row, people ...person) int64 {
		var wg sync.WaitGroup
		var good atomic.Int64
		for i := range 24 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if _, err := b.s.yes(people[i%len(people)], sl.I("id"), sl.S("mark")); err == nil {
					good.Add(1)
				}
			}()
		}
		wg.Wait()
		return good.Load()
	}
	sl := b.propose("pay", map[string]string{"amount": "5"})
	if hits.Load() != 0 {
		t.Fatal("sent before a yes")
	}
	if n := press(sl, b.owner, b.two); n != 1 || hits.Load() != 1 {
		t.Fatalf("%d yes counted, %d requests", n, hits.Load())
	}
	b.want(sl.I("id"), "done")
	if used := b.s.a.DB.Int("SELECT COALESCE(SUM(n),0) FROM usage WHERE workspace_id=? AND metric='sends'", b.ws); used != 1 {
		t.Fatalf("%d counted", used)
	}
	// two people: one person alone never sends, however often they press
	sl = b.propose("wipe", nil)
	if press(sl, b.owner); hits.Load() != 1 {
		t.Fatal("one person was enough for a risky command")
	}
	b.want(sl.I("id"), "second")
	if n := press(sl, b.two); n != 1 || hits.Load() != 2 {
		t.Fatalf("second yes: %d, %d requests", n, hits.Load())
	}
	// a wrong fingerprint, a no, and a yes after the no
	sl = b.propose("pay", map[string]string{"amount": "6"})
	if _, err := b.s.yes(b.owner, sl.I("id"), strings.Repeat("0", 32)); err == nil {
		t.Fatal("yes to something that was not shown")
	}
	if err := b.s.decline(b.two, sl.I("id"), "no"); err != nil {
		t.Fatal(err)
	}
	if n := press(sl, b.owner); n != 0 || hits.Load() != 2 {
		t.Fatal("sent after a no")
	}
}

func TestRestart(t *testing.T) {
	var hits atomic.Int64
	out := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1); fmt.Fprint(w, `{}`) }))
	defer out.Close()
	b := setup(t, out.URL, true)
	b.cmd("pay", "POST", false)
	sl := b.propose("pay", nil)
	if _, err := b.s.a.DB.Run("UPDATE slips SET status='sending', tries=1, sent_at=? WHERE id=?", platform.Now(), sl.I("id")); err != nil {
		t.Fatal(err)
	}
	if err := b.s.recover(); err != nil {
		t.Fatal(err)
	}
	b.s.clock(time.Now())
	b.s.tidy(time.Now())
	r := b.want(sl.I("id"), "unknown")
	if hits.Load() != 0 || !strings.Contains(r.S("outcome"), "check") {
		t.Fatal("sent again after a restart")
	}
	if _, err := b.s.yes(b.owner, sl.I("id"), sl.S("mark")); err == nil {
		t.Fatal("a yes sends an unknown one again")
	}
	if err := b.s.again(b.owner, sl.I("id")); err != nil || hits.Load() != 1 {
		t.Fatal("again", err)
	}
	b.want(sl.I("id"), "done")
}

func TestStandingLimits(t *testing.T) {
	var hits atomic.Int64
	out := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1); fmt.Fprint(w, `{}`) }))
	defer out.Close()
	b := setup(t, out.URL, true)
	cmd := b.cmd("pay", "POST", false, field("amount", "number"), field("client", "text"))
	give := func(r Row) int64 {
		r["workspace_id"], r["command_id"], r["cmd_rev"], r["conn_rev"], r["created_by"], r["created_at"] = b.ws, cmd.I("id"), cmd.I("rev"), 1, b.owner.uid, 1
		if r["until"] == nil {
			r["until"] = platform.Now() + 1000
		}
		return b.put("standing", r)
	}
	many := func(n int, given map[string]string) int64 {
		before := hits.Load()
		var wg sync.WaitGroup
		for range n {
			wg.Add(1)
			go func() { defer wg.Done(); b.propose("pay", given) }()
		}
		wg.Wait()
		return hits.Load() - before
	}
	id := give(Row{"per_day": 7, "amount_max": 100e6, "sum_day": 250e6})
	if n := many(20, map[string]string{"amount": "60"}); n != 4 {
		t.Fatalf("%d went out, the sum allows 4", n)
	}
	if n := many(20, map[string]string{"amount": "1"}); n != 3 {
		t.Fatalf("%d went out, the number allows 3 more", n)
	}
	_, _ = b.s.a.DB.Run("UPDATE standing SET status='ended' WHERE id=?", id)
	id = give(Row{"per_day": 50, "amount_max": 100e6, "only_field": "client", "only_value": "C-1"})
	for _, g := range []map[string]string{{"amount": "100.01", "client": "C-1"}, {"amount": "-5", "client": "C-1"}, {"amount": "5", "client": "C-2"}, {"client": "C-1"}, {"amount": "5", "client": "c-1"}} {
		if n := many(1, g); n != 0 {
			t.Errorf("%v went out", g)
		}
	}
	if n := many(1, map[string]string{"amount": "100.00", "client": "C-1"}); n != 1 {
		t.Error("inside of the limits, and it waits")
	}
	_, _ = b.s.a.DB.Run("UPDATE commands SET rev=rev+1 WHERE id=?", cmd.I("id"))
	if n := many(1, map[string]string{"amount": "1", "client": "C-1"}); n != 0 {
		t.Error("the approval outlived a change of the command")
	}
	cmd["rev"] = cmd.I("rev") + 1
	give(Row{"per_day": 50, "until": platform.Now() - 1})
	if n := many(1, map[string]string{"amount": "1"}); n != 0 {
		t.Error("the approval outlived its end")
	}
	give(Row{"per_day": 50})
	p := b.owner
	p.origin = "event"
	c, conn, _ := b.s.command(b.ws, "pay")
	if id, err := b.s.propose(p, c, conn, map[string]string{"amount": "1"}, extra{}); err != nil || b.get(id).S("status") != "waiting" {
		t.Error("an approval for people covered an event")
	}
}

func TestPlanLimit(t *testing.T) {
	var hits atomic.Int64
	out := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1); fmt.Fprint(w, `{}`) }))
	defer out.Close()
	b := setup(t, out.URL, true)
	b.cmd("pay", "POST", false)
	if err := b.s.a.Spend(b.ws, "sends", 98); err != nil {
		t.Fatal(err)
	}
	list := []Row{}
	for range 10 {
		list = append(list, b.propose("pay", nil))
	}
	var wg sync.WaitGroup
	for _, sl := range list {
		wg.Add(1)
		go func() { defer wg.Done(); _, _ = b.s.yes(b.owner, sl.I("id"), sl.S("mark")) }()
	}
	wg.Wait()
	if hits.Load() != 2 {
		t.Fatalf("%d went out, the plan has room for 2", hits.Load())
	}
	if n := b.s.a.DB.Int("SELECT COUNT(*) FROM slips WHERE status='waiting' AND first_by=0"); n != 8 {
		t.Fatalf("%d wait as before", n)
	}
}

func TestChangedMeanwhile(t *testing.T) {
	var hits atomic.Int64
	out := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1); fmt.Fprint(w, `{}`) }))
	defer out.Close()
	b := setup(t, out.URL, true)
	for i, q := range []string{"UPDATE connections SET rev=rev+1 WHERE slug='out'", "UPDATE commands SET rev=rev+1 WHERE word='pay'", "UPDATE commands SET status='off' WHERE word='pay'", "UPDATE connections SET status='paused' WHERE slug='out'", "DELETE FROM commands WHERE word='pay'"} {
		if i == 0 {
			b.cmd("pay", "POST", false)
		}
		_, _ = b.s.a.DB.Run("UPDATE commands SET status='on'")
		_, _ = b.s.a.DB.Run("UPDATE connections SET status='active'")
		sl := b.propose("pay", nil)
		if _, err := b.s.a.DB.Run(q); err != nil {
			t.Fatal(err)
		}
		if _, err := b.s.yes(b.owner, sl.I("id"), sl.S("mark")); err == nil {
			t.Errorf("%s: still sent", q)
		}
		b.want(sl.I("id"), "void")
	}
	if hits.Load() != 0 {
		t.Fatal("something was sent")
	}
}

func TestAnswers(t *testing.T) {
	var hits, flaky atomic.Int64
	var mu sync.Mutex
	leaked := []string{}
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		leaked = append(leaked, r.URL.Path+" "+r.Header.Get("Authorization"))
		mu.Unlock()
	}))
	defer other.Close()
	var out *httptest.Server
	out = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		body, _ := io.ReadAll(r.Body)
		switch r.URL.Path {
		case "/away", "/go":
			http.Redirect(w, r, other.URL+"/x", http.StatusTemporaryRedirect)
		case "/near":
			http.Redirect(w, r, "/list", http.StatusFound)
		case "/list":
			if r.Header.Get("Authorization") != "Bearer "+secret {
				w.WriteHeader(401)
				return
			}
			fmt.Fprint(w, `{"items":[{"id":1}]}`)
		case "/round":
			http.Redirect(w, r, "/round", http.StatusFound)
		case "/flaky":
			if flaky.Add(1) < 3 {
				w.WriteHeader(503)
				return
			}
			fmt.Fprint(w, `[]`)
		case "/cut", "/cutread":
			c, _, _ := w.(http.Hijacker).Hijack()
			_ = c.Close()
		case "/oops":
			w.WriteHeader(502)
		case "/huge":
			fmt.Fprint(w, `["`+strings.Repeat("a", 2<<20)+`"]`)
		case "/deep":
			fmt.Fprint(w, strings.Repeat("[", 200000))
		case "/file":
			w.Header().Set("Content-Type", "application/zip")
			fmt.Fprint(w, "PK\x00\x01")
		case "/half":
			w.Header().Set("Content-Length", "500")
			fmt.Fprint(w, `{"id":`)
		case "/echo":
			w.WriteHeader(422)
			fmt.Fprintf(w, `{"%s":"x","message":"key %s is bad","h":%q,"sent":%s,"b":"%s"}`, secret, secret, r.Header.Get("Authorization"), body, base64.StdEncoding.EncodeToString([]byte(":"+secret)))
		}
	}))
	defer out.Close()
	b := setup(t, out.URL, true)
	for _, x := range []struct {
		word, method, status string
		hits                 int64
	}{
		{"near", "GET", "done", 2}, {"away", "GET", "failed", 1}, {"round", "GET", "failed", 4}, {"flaky", "GET", "done", 3}, {"cutread", "GET", "failed", 3}, {"huge", "GET", "failed", 1}, {"deep", "GET", "done", 1}, {"file", "GET", "done", 1},
		{"go", "POST", "unknown", 1}, {"cut", "POST", "unknown", 1}, {"oops", "PUT", "unknown", 1}, {"half", "POST", "done", 1},
	} {
		b.cmd(x.word, x.method, false)
		before := hits.Load()
		sl := b.propose(x.word, nil)
		if x.method != "GET" {
			if _, err := b.s.yes(b.owner, sl.I("id"), sl.S("mark")); err != nil {
				t.Fatal(err)
			}
		}
		r := b.get(sl.I("id"))
		if r.S("status") != x.status || hits.Load()-before != x.hits {
			t.Errorf("%s: %s after %d requests, want %s after %d (%s)", x.word, r.S("status"), hits.Load()-before, x.status, x.hits, r.S("outcome"))
		}
	}
	if len(leaked) > 0 {
		t.Errorf("another address was asked: %q", leaked)
	}
	// secrets and hidden values stay out of everything that is kept
	f := field("pin", "text")
	f.Hidden = true
	b.cmd("echo", "POST", false, f)
	sl := b.propose("echo", map[string]string{"pin": "hush4711"})
	if _, err := b.s.yes(b.owner, sl.I("id"), sl.S("mark")); err != nil {
		t.Fatal(err)
	}
	r := b.want(sl.I("id"), "failed")
	all := toJSON(r) + b.s.a.Open(r.S("answer")) + b.s.a.Open(r.S("shown")) + b.s.a.Open(r.S("input")) + b.s.a.Open(r.S("request"))
	for _, x := range []string{secret, "hush4711", base64.StdEncoding.EncodeToString([]byte(":" + secret))} {
		if strings.Contains(all, x) {
			t.Errorf("%q was kept", x)
		}
	}
	if !strings.Contains(b.s.a.Open(r.S("answer")), "is bad") {
		t.Error("the rest of the answer is missing")
	}
	_, _ = b.s.a.DB.Run("PRAGMA wal_checkpoint(TRUNCATE)")
	for _, name := range []string{"app.db", "app.db-wal"} {
		if raw, _ := os.ReadFile(b.dir + "/" + name); strings.Contains(string(raw), "hush4711") || strings.Contains(string(raw), secret) {
			t.Errorf("%s has a secret in the open", name)
		}
	}
}

func TestPrivateAddress(t *testing.T) {
	var hits atomic.Int64
	out := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1) }))
	defer out.Close()
	_, port, _ := strings.Cut(strings.TrimPrefix(out.URL, "http://"), ":")
	for _, base := range []string{out.URL, "http://localhost:" + port, "http://[::1]:" + port, "http://0.0.0.0:" + port, "http://[::ffff:127.0.0.1]:" + port, "http://169.254.169.254"} {
		b := setup(t, base, false)
		b.cmd("read", "GET", false)
		b.cmd("write", "POST", false)
		r := b.propose("read", nil)
		sl := b.propose("write", nil)
		if _, err := b.s.yes(b.owner, sl.I("id"), sl.S("mark")); err != nil {
			t.Fatal(err)
		}
		if w := b.get(sl.I("id")); r.S("status") != "failed" || w.S("status") != "failed" || !strings.Contains(w.S("outcome"), "Nothing was sent") {
			t.Errorf("%s: %s, %s", base, r.S("outcome"), w.S("outcome"))
		}
	}
	if hits.Load() > 0 {
		t.Fatal("a private address was reached")
	}
}

func TestOAuth(t *testing.T) {
	var asked atomic.Int64
	bad := atomic.Bool{}
	login := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		u, p, _ := r.BasicAuth()
		if _ = r.ParseForm(); u != "me" || p != "very%2Bsecret%2Fkey+7" || r.Form.Get("grant_type") != "client_credentials" || bad.Load() {
			w.WriteHeader(400)
			fmt.Fprint(w, "wrong: "+secret)
			return
		}
		fmt.Fprint(w, `{"access_token":"tok-1","expires_in":3600}`)
	}))
	defer login.Close()
	out := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"got":%q}`, r.Header.Get("Authorization"))
	}))
	defer out.Close()
	b := setup(t, out.URL, true)
	if _, err := b.s.a.DB.Run("UPDATE connections SET auth='oauth', auth_user='me', token_url=?, secret_host=? WHERE id=?", login.URL+"/t", action.Host(login.URL), b.conn); err != nil {
		t.Fatal(err)
	}
	b.cmd("read", "GET", false)
	for range 3 {
		r := b.want(b.propose("read", nil).I("id"), "done")
		if a := b.s.a.Open(r.S("answer")); strings.Contains(a, "tok-1") || !strings.Contains(a, "Bearer") {
			t.Fatal(a)
		}
	}
	if asked.Load() != 1 {
		t.Errorf("%d tokens were fetched", asked.Load())
	}
	bad.Store(true)
	b.s.tokens.drop("")
	if r := b.want(b.propose("read", nil).I("id"), "failed"); strings.Contains(r.S("outcome"), "secret") || !strings.Contains(r.S("outcome"), "400") {
		t.Error(r.S("outcome"))
	}
	// a secret that was saved for another address goes nowhere
	_, _ = b.s.a.DB.Run("UPDATE connections SET token_url='http://elsewhere.example/t' WHERE id=?", b.conn)
	if r := b.want(b.propose("read", nil).I("id"), "failed"); !strings.Contains(r.S("outcome"), "another address") {
		t.Error(r.S("outcome"))
	}
}

func TestChain(t *testing.T) {
	var mu sync.Mutex
	seen := []string{}
	out := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		seen = append(seen, r.URL.Path+" "+string(body))
		mu.Unlock()
		fmt.Fprint(w, `{"id":"{client} /wipe {1.id}","n":2}`)
	}))
	defer out.Close()
	b := setup(t, out.URL, true)
	b.cmd("make", "POST", false, field("client", "text"))
	b.cmd("bill", "POST", false, field("ref", "text"), field("n", "integer"))
	b.cmd("wipe", "POST", false)
	steps, err := b.s.readChain(b.ws, "/make client={client}\n/bill ref={1.id} n={1.n}")
	if err != nil {
		t.Fatal(err)
	}
	b.put("chains", Row{"workspace_id": b.ws, "word": "vend", "title": "Sell", "steps": toJSON(steps), "created_by": b.owner.uid, "created_at": 1, "updated_at": 1})
	ch, _ := b.s.a.DB.One("SELECT * FROM chains WHERE workspace_id=? AND word='vend'", b.ws)
	begin := func() (int64, Row) {
		run, err := b.s.startChain(b.owner, ch, map[string]string{"client": "{1.id} x"})
		if err != nil {
			t.Fatal(err)
		}
		sl, _ := b.s.a.DB.One("SELECT * FROM slips WHERE run_id=? AND step=1", run)
		return run, sl
	}
	run, sl := begin()
	yes := func(sl Row) error { _, err := b.s.yes(b.owner, sl.I("id"), sl.S("mark")); return err }
	if err := yes(sl); err != nil {
		t.Fatal(err)
	}
	two, _ := b.s.a.DB.One("SELECT * FROM slips WHERE run_id=? AND step=2", run)
	if two.S("status") != "waiting" || len(seen) != 1 {
		t.Fatal("the second step did not wait", two, seen)
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() { defer wg.Done(); b.s.advance(run); _ = yes(two) }()
	}
	wg.Wait()
	if len(seen) != 2 || !strings.Contains(seen[0], `"{1.id} x"`) || !strings.Contains(seen[1], `"{client} /wipe {1.id}"`) || !strings.Contains(seen[1], `"n":2`) {
		t.Fatalf("%q", seen)
	}
	if r, _ := b.s.a.DB.One("SELECT status FROM chainruns WHERE id=?", run); r.S("status") != "done" {
		t.Fatal(r)
	}
	// a stopped chain sends nothing any more
	run, sl = begin()
	_, _ = b.s.a.DB.Run("UPDATE chainruns SET status='stopped' WHERE id=?", run)
	if err := yes(sl); err == nil || len(seen) != 2 {
		t.Fatal("sent after the stop")
	}
	b.s.advance(run)
	if r, _ := b.s.a.DB.One("SELECT status FROM chainruns WHERE id=?", run); r.S("status") != "stopped" {
		t.Fatal("the stop was undone")
	}
	for _, bad := range []string{"", "/nothing", "/bill ref={2.id}", "/make client={client", "/make client={a b}", strings.Repeat("/wipe\n", 9), "/make --dry"} {
		if _, err := b.s.readChain(b.ws, bad); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
}

func TestNext(t *testing.T) {
	berlin := place("Europe/Berlin")
	for _, x := range []struct{ now, every, clock, want string }{
		{"2027-03-27T12:00:00Z", "daily", "02:30", "2027-03-28T01:30:00Z"}, // this time does not exist on that day
		{"2027-10-30T12:00:00Z", "daily", "02:30", "2027-10-31T01:30:00Z"}, // here it exists twice, and it is used once
		{"2027-10-31T01:30:00Z", "daily", "02:30", "2027-11-01T01:30:00Z"},
		{"2027-01-31T12:00:00Z", "monthly", "09:00", "2027-02-28T08:00:00Z"},
		{"2027-01-01T12:00:00Z", "weekdays", "09:00", "2027-01-04T08:00:00Z"},
	} {
		now, _ := time.Parse(time.RFC3339, x.now)
		got, err := next(now, x.every, x.clock, 31, berlin)
		if err != nil || got.UTC().Format(time.RFC3339) != x.want {
			t.Errorf("%s %s after %s: %s, %v", x.every, x.clock, x.now, got.UTC().Format(time.RFC3339), err)
		}
	}
	if _, err := next(time.Now(), "daily", "25:00", 0, berlin); err == nil {
		t.Error("25:00 was accepted")
	}
}

func TestEventSignature(t *testing.T) {
	body, now := []byte(`{"a":1}`), int64(1800000000)
	head := func(at int64) string { return fmt.Sprintf("t=%d,v1=%s", at, signEvent("s", at, body)) }
	for h, want := range map[string]bool{head(now): true, head(now - 299): true, head(now - 301): false, head(now + 301): false, "": false, "v1=" + signEvent("s", 0, body): false, "t=0,v1=" + signEvent("s", 0, body): false, strings.Replace(head(now), fmt.Sprint(now), fmt.Sprint(now-1), 1): false} {
		if goodSign("s", h, body, now) != want {
			t.Errorf("%q", h)
		}
	}
	if goodSign("other", head(now), body, now) {
		t.Error("another secret")
	}
	v, _ := action.Decode([]byte(`{"a":{"b":"{event.c} \" /wipe"},"c":[1]}`))
	if s, err := fillEvent("x {event.a.b}", v); err != nil || s != `x {event.c} " /wipe` {
		t.Error(s, err)
	}
	if _, err := fillEvent("{event.c}", v); err == nil {
		t.Error("a list became a value")
	}
}

func TestMicros(t *testing.T) {
	for n, want := range map[int64]string{500e6: "500", 49500000: "49.50", 1: "0.000001", 0: "0", 1230000: "1.23", 100100000: "100.10"} {
		if got := micros(n); got != want {
			t.Errorf("%d: %s, want %s", n, got, want)
		}
	}
}
