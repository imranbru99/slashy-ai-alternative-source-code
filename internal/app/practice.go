package app

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptrace"
	"slices"
	"strings"
	"time"

	"github.com/imranbru99/slashy-ai-alternative-source-code/internal/action"
	"github.com/imranbru99/slashy-ai-alternative-source-code/internal/openapi"
	"github.com/imranbru99/slashy-ai-alternative-source-code/internal/platform"
)

// The practice system is a small back office of its own with an own address, own key and
// own tables. Commands reach it like any other system, through its HTTP interface.

//go:embed practice.yaml
var practiceFile []byte

const practiceSchema = `
CREATE TABLE IF NOT EXISTS practice(workspace_id INTEGER PRIMARY KEY REFERENCES workspaces(id) ON DELETE CASCADE, key_hash TEXT NOT NULL UNIQUE, mood TEXT NOT NULL DEFAULT 'normal', next_no INTEGER NOT NULL DEFAULT 1);
CREATE TABLE IF NOT EXISTS practice_things(workspace_id INTEGER NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE, kind TEXT NOT NULL, code TEXT NOT NULL, data TEXT NOT NULL, created_at INTEGER NOT NULL, PRIMARY KEY(workspace_id,kind,code));
CREATE TABLE IF NOT EXISTS practice_keys(workspace_id INTEGER NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE, key TEXT NOT NULL, body TEXT NOT NULL, code INTEGER NOT NULL, answer TEXT NOT NULL, created_at INTEGER NOT NULL, PRIMARY KEY(workspace_id,key));
`

var moods = []string{"normal", "lose", "error", "refuse"}

var errLost = errors.New("the answer was lost")

// practiceRoad carries requests to the practice system inside of this process, because the
// address of this server may be private. The handler and its key check are the same.
type practiceRoad struct {
	s  *service
	ws int64
}

type memo struct {
	h    http.Header
	code int
	b    bytes.Buffer
}

func (m *memo) Header() http.Header         { return m.h }
func (m *memo) Write(b []byte) (int, error) { return m.b.Write(b) }
func (m *memo) WriteHeader(c int)           { m.code = c }

func (p practiceRoad) RoundTrip(r *http.Request) (*http.Response, error) {
	if t := httptrace.ContextClientTrace(r.Context()); t != nil && t.GotConn != nil {
		t.GotConn(httptrace.GotConnInfo{})
	}
	defer r.Body.Close()
	m := &memo{h: http.Header{}, code: 200}
	if lost := p.s.practiceServe(m, r); lost {
		return nil, errLost
	}
	return &http.Response{Status: http.StatusText(m.code), StatusCode: m.code, Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1, Header: m.h, Body: io.NopCloser(&m.b), ContentLength: int64(m.b.Len()), Request: r}, nil
}

type practiceError struct {
	code int
	text string
}

func (e practiceError) Error() string { return e.text }

// practiceServe answers one request. It reports true when the answer is to get lost on the way.
func (s *service) practiceServe(w http.ResponseWriter, r *http.Request) bool {
	say := func(code int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(v)
	}
	key, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	p, _ := s.a.DB.One("SELECT p.* FROM practice p JOIN workspaces w ON w.id=p.workspace_id AND w.status='active' WHERE p.key_hash=?", platform.Hash(key))
	if p == nil {
		say(401, Row{"error": "unknown key"})
		return false
	}
	ws := p.I("workspace_id")
	if !s.a.Allow(fmt.Sprintf("practice:%d", ws), 240, time.Minute) {
		say(429, Row{"error": "too many requests"})
		return false
	}
	body := map[string]any{}
	raw, _ := io.ReadAll(io.LimitReader(r.Body, 64<<10))
	if len(raw) > 0 {
		v, err := action.Decode(raw)
		m, ok := v.(map[string]any)
		if err != nil || !ok {
			say(400, Row{"error": "the body is no JSON object"})
			return false
		}
		body = m
	}
	change := r.Method != "GET"
	mood := "normal"
	if change {
		mood = p.S("mood")
		if mood != "normal" { // a mood lasts for one change
			if n, _ := s.a.DB.Changed("UPDATE practice SET mood='normal' WHERE workspace_id=? AND mood=?", ws, mood); n == 0 {
				mood = "normal"
			}
		}
	}
	switch mood {
	case "refuse":
		say(422, Row{"error": "the month is closed"})
		return false
	case "error":
		say(500, Row{"error": "the practice system has a bad day"})
		return false
	}
	var code int
	var out any
	err := s.do(func(q query) error {
		idem := r.Header.Get("Idempotency-Key")
		if idem != "" && change {
			old, err := one(q, "SELECT * FROM practice_keys WHERE workspace_id=? AND key=?", ws, idem)
			if err != nil {
				return err
			}
			if old != nil {
				if old.S("body") != string(raw) {
					return practiceError{409, "this key was used for something else"}
				}
				code, out = int(old.I("code")), json.RawMessage(old.S("answer"))
				return nil
			}
		}
		var err error
		if code, out, err = practiceDo(q, ws, r, body); err != nil {
			return err
		}
		if idem != "" && change {
			_, err = q.Exec("INSERT INTO practice_keys(workspace_id,key,body,code,answer,created_at) VALUES(?,?,?,?,?,?)", ws, platform.Trunc(200, idem), string(raw), code, toJSON(out), platform.Now())
		}
		return err
	})
	var pe practiceError
	switch {
	case errors.As(err, &pe):
		say(pe.code, Row{"error": pe.text})
	case err != nil:
		say(500, Row{"error": "internal error"})
	case mood == "lose":
		return true
	default:
		say(code, out)
	}
	return false
}

type thing map[string]any

func things(q query, ws int64, kind string) ([]thing, error) {
	rs, err := q.Query("SELECT data FROM practice_things WHERE workspace_id=? AND kind=? ORDER BY code", ws, kind)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	out := []thing{}
	for rs.Next() {
		var d string
		if err := rs.Scan(&d); err != nil {
			return nil, err
		}
		v, _ := action.Decode([]byte(d))
		m, _ := v.(map[string]any)
		out = append(out, m)
	}
	return out, rs.Err()
}

func find(q query, ws int64, kind, code string) (thing, error) {
	l, err := things(q, ws, kind)
	for _, t := range l {
		if t.s("id") == code {
			return t, err
		}
	}
	if err == nil {
		err = practiceError{404, "there is no " + kind + " " + action.Plain(code, 40)}
	}
	return nil, err
}

func (t thing) s(k string) string { return action.Text(t[k]) }

func put(q query, ws int64, kind string, t thing, at int64) error {
	_, err := q.Exec("INSERT INTO practice_things(workspace_id,kind,code,data,created_at) VALUES(?,?,?,?,?) ON CONFLICT(workspace_id,kind,code) DO UPDATE SET data=excluded.data", ws, kind, t.s("id"), toJSON(t), at)
	return err
}

func number(q query, ws int64, prefix string) (string, error) {
	r, err := one(q, "UPDATE practice SET next_no=next_no+1 WHERE workspace_id=? RETURNING next_no-1 AS n", ws)
	return fmt.Sprintf("%s-%d", prefix, 2000+r.I("n")), err
}

func euro(micros int64) json.Number {
	c := (micros + 5000) / 10000
	return json.Number(fmt.Sprintf("%d.%02d", c/100, c%100))
}

func amount(v any) (int64, error) {
	n, ok := action.Micros(action.Text(v))
	if !ok || n <= 0 || n%10000 != 0 {
		return 0, practiceError{422, "an amount is more than 0 and has two digits after the point"}
	}
	return n, nil
}

func practiceDo(q query, ws int64, r *http.Request, body thing) (int, any, error) {
	path := strings.Split(strings.Trim(strings.TrimPrefix(r.URL.Path, "/practice/v1"), "/"), "/")
	at := func(i int) string {
		if i < len(path) {
			return path[i]
		}
		return ""
	}
	get, post := r.Method == "GET", r.Method == "POST"
	list := func(kind string, keep func(thing) bool) (int, any, error) {
		l, err := things(q, ws, kind)
		out := []thing{}
		for _, t := range l {
			if keep(t) {
				out = append(out, t)
			}
		}
		return 200, Row{"items": out, "count": len(out)}, err
	}
	is := func(t thing, k string) bool { x := r.URL.Query().Get(k); return x == "" || t.s(k) == x }
	switch {
	case get && len(path) == 1 && path[0] == "clients":
		return list("client", func(thing) bool { return true })
	case get && len(path) == 2 && path[0] == "clients":
		t, err := find(q, ws, "client", at(1))
		return 200, t, err
	case get && len(path) == 1 && path[0] == "stock":
		return list("item", func(t thing) bool {
			b := r.URL.Query().Get("below")
			return b == "" || action.Compare(t.s("count"), b) < 0
		})
	case r.Method == "PATCH" && len(path) == 2 && path[0] == "stock":
		t, err := find(q, ws, "item", at(1))
		if err != nil {
			return 0, nil, err
		}
		n, ok := body["count"].(json.Number)
		if v, isInt := action.Micros(n.String()); !ok || !isInt || v < 0 || v%1e6 != 0 {
			return 0, nil, practiceError{422, "a count is a whole number"}
		}
		out := thing{"before": t["count"]}
		t["count"] = n
		for k, v := range t {
			out[k] = v
		}
		return 200, out, put(q, ws, "item", t, platform.Now())
	case get && len(path) == 1 && path[0] == "orders":
		return list("order", func(t thing) bool { return is(t, "client") && is(t, "status") })
	case post && len(path) == 1 && path[0] == "orders":
		c, err := find(q, ws, "client", body.s("client"))
		if err != nil {
			return 0, nil, err
		}
		it, err := find(q, ws, "item", body.s("item"))
		if err != nil {
			return 0, nil, err
		}
		n, ok := action.Micros(body.s("quantity"))
		have, _ := action.Micros(it.s("count"))
		if !ok || n <= 0 || n%1e6 != 0 {
			return 0, nil, practiceError{422, "a quantity is a whole number"}
		}
		if n > have {
			return 0, nil, practiceError{422, "only " + it.s("count") + " of " + it.s("name") + " are in stock"}
		}
		id, err := number(q, ws, "O")
		if err != nil {
			return 0, nil, err
		}
		price, _ := action.Micros(it.s("price"))
		o := thing{"id": id, "client": c["id"], "client_name": c["name"], "item": it["id"], "item_name": it["name"], "quantity": json.Number(fmt.Sprint(n / 1e6)), "total": euro(price * (n / 1e6)), "status": "open", "note": body.s("note")}
		it["count"] = json.Number(fmt.Sprint((have - n) / 1e6))
		if err := put(q, ws, "item", it, 0); err != nil {
			return 0, nil, err
		}
		return 201, o, put(q, ws, "order", o, platform.Now())
	case post && len(path) == 3 && path[0] == "orders" && path[2] == "cancel":
		o, err := find(q, ws, "order", at(1))
		if err != nil {
			return 0, nil, err
		}
		if o.s("status") != "open" {
			return 0, nil, practiceError{409, "this order is " + o.s("status")}
		}
		it, err := find(q, ws, "item", o.s("item"))
		if err != nil {
			return 0, nil, err
		}
		have, _ := action.Micros(it.s("count"))
		n, _ := action.Micros(o.s("quantity"))
		it["count"], o["status"] = json.Number(fmt.Sprint((have+n)/1e6)), "cancelled"
		if err := put(q, ws, "item", it, 0); err != nil {
			return 0, nil, err
		}
		return 200, o, put(q, ws, "order", o, 0)
	case get && len(path) == 1 && path[0] == "invoices":
		return list("invoice", func(t thing) bool { return is(t, "status") })
	case post && len(path) == 1 && path[0] == "invoices":
		c, err := find(q, ws, "client", body.s("client"))
		if err != nil {
			return 0, nil, err
		}
		n, err := amount(body["amount"])
		if err != nil {
			return 0, nil, err
		}
		if x := body.s("order"); x != "" {
			if _, err := find(q, ws, "order", x); err != nil {
				return 0, nil, err
			}
		}
		id, err := number(q, ws, "INV")
		if err != nil {
			return 0, nil, err
		}
		due := body.s("due")
		if due == "" {
			due = time.Now().UTC().AddDate(0, 0, 14).Format("2006-01-02")
		}
		v := thing{"id": id, "client": c["id"], "client_name": c["name"], "amount": euro(n), "currency": "EUR", "due": due, "order": body.s("order"), "memo": body.s("memo"), "status": "open"}
		return 201, v, put(q, ws, "invoice", v, platform.Now())
	case post && len(path) == 3 && path[0] == "invoices" && path[2] == "void":
		v, err := find(q, ws, "invoice", at(1))
		if err != nil {
			return 0, nil, err
		}
		if v.s("status") != "open" {
			return 0, nil, practiceError{409, "this invoice is " + v.s("status")}
		}
		v["status"] = "void"
		return 200, v, put(q, ws, "invoice", v, 0)
	case post && len(path) == 1 && path[0] == "refunds":
		v, err := find(q, ws, "invoice", body.s("invoice"))
		if err != nil {
			return 0, nil, err
		}
		n, err := amount(body["amount"])
		if err != nil {
			return 0, nil, err
		}
		if v.s("status") != "open" || action.Compare(body.s("amount"), v.s("amount")) > 0 {
			return 0, nil, practiceError{422, "a refund needs an open invoice and cannot be larger than it"}
		}
		v["status"] = "refunded"
		if err := put(q, ws, "invoice", v, 0); err != nil {
			return 0, nil, err
		}
		id, err := number(q, ws, "R")
		if err != nil {
			return 0, nil, err
		}
		f := thing{"id": id, "invoice": v["id"], "client_name": v["client_name"], "amount": euro(n), "reason": body.s("reason")}
		return 201, f, put(q, ws, "refund", f, platform.Now())
	}
	return 0, nil, practiceError{404, "there is nothing at this address"}
}

func (s *service) practiceRoutes() {
	a := s.a
	for _, m := range []string{"GET", "POST", "PATCH"} {
		a.Mux.HandleFunc(m+" /practice/v1/", func(w http.ResponseWriter, r *http.Request) {
			if s.practiceServe(w, r) {
				panic(http.ErrAbortHandler) // the connection closes without an answer
			}
		})
	}
	a.Mux.HandleFunc("GET /practice/openapi.yaml", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/yaml; charset=utf-8")
		_, _ = w.Write(practiceFile)
	})
	a.Member("GET /app/practice", "viewer", func(c *ctx) error {
		p, err := a.DB.One("SELECT * FROM practice WHERE workspace_id=?", c.WSID())
		if err != nil {
			return err
		}
		if p == nil {
			return c.Render("practice", Row{"Title": "Practice system", "Missing": true})
		}
		data := Row{"Title": "Practice system", "Mood": p.S("mood"), "Address": a.Cfg.BaseURL + "/practice/v1"}
		for _, k := range [][2]string{{"client", "Clients"}, {"item", "Items"}, {"order", "Orders"}, {"invoice", "Invoices"}, {"refund", "Refunds"}} {
			l, err := things(a.DB, c.WSID(), k[0])
			if err != nil {
				return err
			}
			if k[0] != "client" && k[0] != "item" {
				slices.Reverse(l)
			}
			rows := []Row{}
			for _, t := range l[:min(len(l), 12)] {
				r := Row{}
				for x, v := range t {
					r[x] = action.Text(v)
				}
				rows = append(rows, r)
			}
			data[k[1]] = rows
		}
		return c.Render("practice", data)
	})
	a.Member("POST /app/practice/mood", "manager", func(c *ctx) error {
		m := c.F("mood")
		if !slices.Contains(moods, m) {
			return fail("Choose one of the four.")
		}
		if _, err := a.DB.Run("UPDATE practice SET mood=? WHERE workspace_id=?", m, c.WSID()); err != nil {
			return err
		}
		return c.Go("/app/practice", map[string]string{"normal": "The practice system works as usual.", "lose": "The next change is carried out, and its answer gets lost.", "error": "The next change is answered with an error.", "refuse": "The next change is refused."}[m])
	})
	a.Member("POST /app/practice/fresh", "manager", func(c *ctx) error {
		key := platform.Token(20)
		err := s.do(func(q query) error {
			for _, t := range []string{"practice_things", "practice_keys", "practice"} {
				if _, err := q.Exec("DELETE FROM "+t+" WHERE workspace_id=?", c.WSID()); err != nil {
					return err
				}
			}
			return s.fillPractice(q, c.WSID(), key)
		})
		if err != nil {
			return err
		}
		n, err := a.DB.Changed("UPDATE connections SET secret=?, secret_host=?, base=?, rev=rev+1, status='active', updated_at=? WHERE workspace_id=? AND kind='practice'", a.Seal(key), action.Host(a.Cfg.BaseURL), a.Cfg.BaseURL+"/practice/v1", platform.Now(), c.WSID())
		if err != nil {
			return err
		}
		if n == 0 {
			if err := s.practiceCommands(c.WSID(), c.UID(), key); err != nil {
				return err
			}
		}
		s.void("workspace_id=? AND NOT (1=1"+intact+")", "The practice system started afresh.", c.WSID())
		c.Audit("practice.fresh", "")
		return c.Go("/app/practice", "The practice system has its first data again.")
	})
}

// fillPractice writes the first data: a small shop for lamps with invented names.
func (s *service) fillPractice(q query, ws int64, key string) error {
	if _, err := q.Exec("INSERT INTO practice(workspace_id,key_hash,next_no) VALUES(?,?,42)", ws, platform.Hash(key)); err != nil {
		return err
	}
	now := platform.Now()
	date := func(d int) string { return time.Now().UTC().AddDate(0, 0, d).Format("2006-01-02") }
	n := func(s string) json.Number { return json.Number(s) }
	for _, t := range []struct {
		kind string
		thing
	}{
		{"client", thing{"id": "C-101", "name": "Osei Interiors", "city": "Leeds", "since": "2021"}},
		{"client", thing{"id": "C-102", "name": "Café Lindqvist", "city": "Malmö", "since": "2023"}},
		{"client", thing{"id": "C-103", "name": "Hotel Baltazar", "city": "Trieste", "since": "2019"}},
		{"client", thing{"id": "C-104", "name": "Moreau & Fils", "city": "Lyon", "since": "2024"}},
		{"client", thing{"id": "C-105", "name": "Studio Hanazono", "city": "Rotterdam", "since": "2025"}},
		{"item", thing{"id": "L-10", "name": "Desk lamp Pico", "count": n("84"), "price": n("39.00"), "shelf": "A1"}},
		{"item", thing{"id": "L-20", "name": "Floor lamp Heron", "count": n("12"), "price": n("148.00"), "shelf": "A4"}},
		{"item", thing{"id": "L-30", "name": "Pendant Bell, brass", "count": n("7"), "price": n("212.50"), "shelf": "B2"}},
		{"item", thing{"id": "L-40", "name": "Wall light Fold", "count": n("31"), "price": n("64.00"), "shelf": "B3"}},
		{"item", thing{"id": "P-01", "name": "Bulb E27, warm", "count": n("460"), "price": n("4.80"), "shelf": "C1"}},
		{"order", thing{"id": "O-2031", "client": "C-103", "client_name": "Hotel Baltazar", "item": "L-40", "item_name": "Wall light Fold", "quantity": n("24"), "total": n("1536.00"), "status": "packed", "note": "Deliver to the back door"}},
		{"order", thing{"id": "O-2036", "client": "C-101", "client_name": "Osei Interiors", "item": "L-20", "item_name": "Floor lamp Heron", "quantity": n("2"), "total": n("296.00"), "status": "open", "note": ""}},
		{"order", thing{"id": "O-2040", "client": "C-102", "client_name": "Café Lindqvist", "item": "L-30", "item_name": "Pendant Bell, brass", "quantity": n("3"), "total": n("637.50"), "status": "open", "note": "Opening on the 9th"}},
		{"invoice", thing{"id": "INV-2032", "client": "C-103", "client_name": "Hotel Baltazar", "amount": n("1536.00"), "currency": "EUR", "due": date(6), "order": "O-2031", "memo": "", "status": "open"}},
		{"invoice", thing{"id": "INV-2037", "client": "C-101", "client_name": "Osei Interiors", "amount": n("296.00"), "currency": "EUR", "due": date(11), "order": "O-2036", "memo": "", "status": "open"}},
	} {
		if err := put(q, ws, t.kind, t.thing, now); err != nil {
			return err
		}
	}
	return nil
}

// practiceCommands reads the description of the practice system in the same way as any other
// file and offers most of it as commands.
func (s *service) practiceCommands(ws, uid int64, key string) error {
	d, err := openapi.Load(practiceFile)
	if err != nil {
		return err
	}
	now := platform.Now()
	conn, err := s.a.DB.Insert("connections", Row{"workspace_id": ws, "name": "Practice system", "slug": "practice", "base": s.a.Cfg.BaseURL + "/practice/v1", "kind": "practice", "auth": "bearer", "secret": s.a.Seal(key), "secret_host": action.Host(s.a.Cfg.BaseURL), "created_by": uid, "created_at": now, "updated_at": now})
	if err != nil {
		return err
	}
	if err := s.describe(conn, d); err != nil {
		return err
	}
	type dress struct {
		cols, amount, undo, back string
		looks                    map[string]action.Lookup
		risky                    bool
	}
	client := action.Lookup{Word: "clients", Value: "id", Label: "name"}
	item := action.Lookup{Word: "stock", Value: "id", Label: "name"}
	order := action.Lookup{Word: "orders", Value: "id", Label: "client_name"}
	invoice := action.Lookup{Word: "invoices", Value: "id", Label: "client_name"}
	ids, clothes := map[string]int64{}, map[string]dress{
		"clients":      {cols: "id=Number, name=Client, city=City, since=Since"},
		"client":       {cols: "id=Number, name=Client, city=City, since=Since", looks: map[string]action.Lookup{"client": client}},
		"stock":        {cols: "id=Item, name=Name, count=Pieces, price=Price, shelf=Shelf"},
		"count-stock":  {cols: "id=Item, name=Name, before=Before, count=Now", undo: "count-stock", back: "item=input.item, count=answer.before", looks: map[string]action.Lookup{"item": item}},
		"orders":       {cols: "id=Order, client_name=Client, item_name=Item, quantity=Pieces, total=Total, status=Status", looks: map[string]action.Lookup{"client": client}},
		"order":        {cols: "id=Order, client_name=Client, item_name=Item, quantity=Pieces, total=Total, status=Status", undo: "cancel-order", back: "order=answer.id", looks: map[string]action.Lookup{"client": client, "item": item}},
		"cancel-order": {cols: "id=Order, client_name=Client, item_name=Item, status=Status", looks: map[string]action.Lookup{"order": order}},
		"invoices":     {cols: "id=Invoice, client_name=Client, amount=Amount, due=Due, status=Status"},
		"invoice":      {cols: "id=Invoice, client_name=Client, amount=Amount, currency=Currency, due=Due, status=Status", amount: "amount", undo: "void-invoice", back: "invoice=answer.id", looks: map[string]action.Lookup{"client": client, "order": order}},
		"void-invoice": {cols: "id=Invoice, client_name=Client, amount=Amount, status=Status", looks: map[string]action.Lookup{"invoice": invoice}},
		"refund":       {cols: "id=Refund, invoice=Invoice, client_name=Client, amount=Amount, reason=Reason", amount: "amount", risky: true, looks: map[string]action.Lookup{"invoice": invoice}},
	}
	for _, op := range d.Ops {
		if op.Problem != "" {
			return fmt.Errorf("practice system: %s: %s", op.Key, op.Problem)
		}
		x := clothes[op.Word]
		for i, f := range op.Command.Fields {
			if l, ok := x.looks[f.Name]; ok {
				op.Command.Fields[i].Lookup, op.Command.Fields[i].Type = l, "choice"
			}
		}
		id, err := s.offer(ws, uid, conn, op)
		if err != nil {
			return err
		}
		ids[op.Word] = id
		if _, err := s.a.DB.Run("UPDATE commands SET answer_cols=?, amount_field=?, risky=? WHERE id=?", toJSON(readColumns(x.cols)), x.amount, x.risky, id); err != nil {
			return err
		}
	}
	for w, x := range clothes {
		if x.undo != "" {
			if _, err := s.a.DB.Run("UPDATE commands SET undo_id=?, undo_map=? WHERE id=?", ids[x.undo], toJSON(readPairs(x.back)), ids[w]); err != nil {
				return err
			}
		}
	}
	return nil
}

// starter gives a new workspace the practice system, one chain and one runbook.
func (s *service) starter(ws, owner int64) error {
	key := platform.Token(20)
	if err := s.do(func(q query) error { return s.fillPractice(q, ws, key) }); err != nil {
		return err
	}
	if err := s.practiceCommands(ws, owner, key); err != nil {
		return err
	}
	steps, err := s.readChain(ws, "/order client={client} item={item} quantity={quantity}\n/invoice client={client} amount={1.total} order={1.id} due=+14d")
	if err != nil {
		return err
	}
	now := platform.Now()
	if _, err := s.a.DB.Insert("chains", Row{"workspace_id": ws, "word": "sell", "title": "Order and invoice", "help": "Places an order and writes the invoice with its total.", "steps": toJSON(steps), "created_by": owner, "created_at": now, "updated_at": now}); err != nil {
		return err
	}
	_, err = s.a.DB.Insert("runbooks", Row{"workspace_id": ws, "title": "Before you pay money back", "word": "refund", "text": "Look at the invoice first: /invoices status=open\nAsk for a photo when the reason is damage.\nA second person has to agree, so leave a word in the team chat.", "created_by": owner, "created_at": now, "updated_at": now})
	return err
}
