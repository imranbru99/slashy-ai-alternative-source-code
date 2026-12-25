package action

import (
	"encoding/json"
	"net/url"
	"strings"
	"testing"
	"time"
)

var now = time.Date(2027, 3, 30, 23, 30, 0, 0, time.UTC)

func invoice() Command {
	return Command{Method: "POST", Path: "/clients/{client}/invoices", Body: "json", Idem: "Idempotency-Key", Fields: []Field{
		{Name: "client", Wire: "client", In: "path", Type: "text", Required: true},
		{Name: "amount", Wire: "amount", Path: []string{"money", "amount"}, In: "body", Type: "number", Required: true, Min: "0.01"},
		{Name: "currency", Wire: "currency", Path: []string{"money", "currency"}, In: "body", Type: "choice", Default: "EUR", Choices: []Choice{{"EUR", "Euro"}, {"USD", "US dollar"}}},
		{Name: "due", Wire: "due", In: "body", Type: "date"},
		{Name: "tags", Wire: "tag", In: "query", Type: "list"},
		{Name: "pin", Wire: "pin", In: "body", Type: "text", Hidden: true},
		{Name: "trace", Wire: "X-Trace", In: "header", Type: "text"},
	}}
}

func TestBuild(t *testing.T) {
	c := invoice()
	v, bad := Fill(c.Fields, map[string]string{"client": "a/b ü", "amount": "0120.50", "currency": "us dollar", "due": "+2d", "tags": "x, y&z", "pin": "1234", "trace": "t1"}, now)
	if len(bad) > 0 {
		t.Fatal(bad)
	}
	r, err := c.Build("https://api.example.test/v1/", v, "k-1", false)
	if err != nil {
		t.Fatal(err)
	}
	if want := "https://api.example.test/v1/clients/a%2Fb%20%C3%BC/invoices?tag=x&tag=y%26z"; r.URL != want {
		t.Error(r.URL)
	}
	if want := `{"money":{"amount":120.50,"currency":"USD"},"due":"2027-04-01","pin":"1234"}`; r.Body != want {
		t.Error(r.Body)
	}
	seen, _ := c.Build("https://api.example.test/v1", v, "k-1", true)
	if strings.Contains(seen.Body, "1234") || !strings.Contains(seen.Body, Covered) {
		t.Error("hidden value is visible", seen.Body)
	}
	if b, _ := json.Marshal(r.Headers); !strings.Contains(string(b), "Idempotency-Key") || !strings.Contains(string(b), "X-Trace") {
		t.Error(string(b))
	}
}

func TestValuesCannotLeaveTheirPlace(t *testing.T) {
	c := invoice()
	for name, values := range map[string][]string{
		"client": {"..", ".", "../admin", "a/../../b", `..\x`, "%2e%2e/x", "a\r\nX: y", "x\x00"},
		"trace":  {"a\r\nX-Evil: 1", "a\nb", "é", "\x7f"},
		"tags":   {"a\nb"},
		"amount": {"1e9", "NaN", "1,200", "0x10", "-0", "0", "99999999999999", "1.1234567", " ", "١٢"},
		"due":    {"31.03.2027", "2027-02-30", "soon"},
		"nope":   {"x"},
	} {
		for _, v := range values {
			in := map[string]string{"client": "c", "amount": "1"}
			in[name] = v
			if _, bad := Fill(c.Fields, in, now); bad[name] == "" {
				t.Errorf("%s=%q was taken", name, v)
			}
		}
	}
	for _, v := range []string{"@evil.test", "//evil.test", "?x=1", "#x", "a?b", "%00", ";x"} {
		vals, bad := Fill(c.Fields, map[string]string{"client": v, "amount": "1"}, now)
		if len(bad) > 0 {
			continue
		}
		r, err := c.Build("https://api.example.test/v1", vals, "", false)
		if err != nil {
			continue
		}
		if u, err := url.Parse(r.URL); err != nil || u.Host != "api.example.test" || u.Path != "/v1/clients/"+v+"/invoices" || u.RawQuery != "" {
			t.Errorf("%q became %s", v, r.URL)
		}
	}
}

func TestCheck(t *testing.T) {
	good := invoice()
	if err := good.Check(); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*Command){
		"host header":   func(c *Command) { c.Fields[6].Wire = "Host" },
		"auth header":   func(c *Command) { c.Fields[6].Wire = "authorization" },
		"broken header": func(c *Command) { c.Fields[6].Wire = "X: y" },
		"key header":    func(c *Command) { c.Fields[6].Wire = "idempotency-key" },
		"path query":    func(c *Command) { c.Path += "?x=1" },
		"path dots":     func(c *Command) { c.Path = "/../clients/{client}/x" },
		"path encoded":  func(c *Command) { c.Path = "/%2e%2e/clients/{client}/x" },
		"empty slot":    func(c *Command) { c.Path += "/{more}" },
		"open slot":     func(c *Command) { c.Path += "/{more" },
		"same place":    func(c *Command) { c.Fields[3].Path = []string{"money"} },
		"same name":     func(c *Command) { c.Fields[3].Name = "pin" },
		"get body":      func(c *Command) { c.Method = "GET" },
		"method":        func(c *Command) { c.Method = "TRACE" },
		"optional path": func(c *Command) { c.Fields[0].Required = false },
		"pattern":       func(c *Command) { c.Fields[5].Pattern = "(" },
	} {
		c := invoice()
		change(&c)
		if c.Check() == nil {
			t.Error(name, "was accepted")
		}
	}
}

func TestBase(t *testing.T) {
	for _, s := range []string{"", "ftp://x.test", "https://", "https://u:p@x.test", "https://x.test/?a", "https://x.test?", "https://x.test/#a", "https://x.test/../y", "https://x .test", "//x.test", "javascript:alert(1)", "https://x.test\\@y.test"} {
		if u, err := Base(s); err == nil {
			t.Errorf("%q was accepted as %s", s, u)
		}
	}
	if Host("https://API.x.test/v1") != Host("https://api.x.test:443") || Host("http://x.test") == Host("https://x.test") || Host("https://x.test:8443") == Host("https://x.test") {
		t.Error("hosts are compared wrongly")
	}
}

func TestLine(t *testing.T) {
	l, err := ParseLine(`/Invoice client="Osei Interiors" amount=120 note="say \"hi\" = now" --dry`)
	if err != nil || l.Word != "invoice" || !l.Dry || l.Args["client"] != "Osei Interiors" || l.Args["note"] != `say "hi" = now` || l.Args["amount"] != "120" {
		t.Fatal(l, err)
	}
	for _, s := range []string{"", "  ", "/", `/x a="b`, "/stock a=1 a=2", "client=Osei", "/st{ock"} {
		if _, err := ParseLine(s); err == nil {
			t.Errorf("%q was read", s)
		}
	}
	fs := invoice().Fields
	l, _ = ParseLine("/invoice Osei Interiors amount=5")
	if v, err := l.Values(fs); err != nil || v["client"] != "Osei Interiors" {
		t.Error(v, err)
	}
	l, _ = ParseLine("/invoice clent=x")
	if _, err := l.Values(fs); err == nil || !strings.Contains(err.Error(), "client") {
		t.Error(err)
	}
	// letters that change their length in lower case
	l, err = ParseLine(`/stock İstanbul=1 “ẞ İ”`)
	if err != nil || l.Bare[0] != "ẞ İ" {
		t.Error(l, err)
	}
}

func TestMatch(t *testing.T) {
	cs := []Choice{{"C-1", "Osei Interiors"}, {"C-2", "Osei Garden"}, {"C-3", "İstanbul Lamps"}, {"C-4", "Mart"}, {"C-5", "Martens"}}
	for in, want := range map[string]string{"C-2": "C-2", "osei interiors": "C-1", "garden": "C-2", "İstanbul": "C-3", "mart": "C-4", "marte": "C-5"} {
		if c, err := Match(cs, in); err != nil || c.Value != want {
			t.Error(in, c, err)
		}
	}
	if _, err := Match(cs, "osei"); err == nil || !strings.Contains(err.Error(), "2 choices") {
		t.Error("a name that fits two was accepted", err)
	}
	if _, err := Match(cs, ""); err == nil {
		t.Error("nothing was accepted")
	}
}

func TestMicros(t *testing.T) {
	for in, want := range map[string]int64{"1": 1e6, "0.000001": 1, "-2.5": -25e5, "999999999999.999999": 999999999999999999} {
		if n, ok := Micros(in); !ok || n != want {
			t.Error(in, n, ok)
		}
	}
	if _, ok := Micros("1e3"); ok {
		t.Error("1e3 was read")
	}
}

func TestCover(t *testing.T) {
	v, err := Decode([]byte(`{"id":1,"access_token":"abc","nested":[{"note":"key is s3cr3t-9 here","pin":4711}],"tokens":{"a":1},"n":123456789012345678901234567890}`))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(Cover(v, []string{"PIN"}, []string{"s3cr3t-9"}))
	for _, s := range []string{"abc", "s3cr3t", "4711"} {
		if strings.Contains(string(b), s) {
			t.Error(s, "is still there", string(b))
		}
	}
	if !strings.Contains(string(b), "123456789012345678901234567890") {
		t.Error("a long number was changed", string(b))
	}
}

func TestDecodeLimits(t *testing.T) {
	for _, s := range []string{strings.Repeat("[", 5000) + strings.Repeat("]", 5000), "[" + strings.Repeat("1,", 300000) + "1]", "{} {}", "{", ""} {
		if _, err := Decode([]byte(s)); err == nil {
			t.Error("read", clip(s, 20))
		}
	}
}

func TestEnvelope(t *testing.T) {
	stock := []Column{{"id", "Item"}, {"name", "Name"}, {"count", "Pieces"}}
	for _, x := range []struct {
		answer string
		cols   []Column
		rows   int
		card   bool
	}{
		{`{"count":2,"items":[{"id":"a","name":"A","count":5},{"id":"b","name":"B","count":6}]}`, stock, 2, false},
		{`{"count":0,"items":[]}`, stock, 0, false},
		{`{"number":"INV-1","total":5,"lines":[{"name":"A"}]}`, []Column{{"number", "Number"}, {"total", "Total"}}, 1, true},
		{`{"number":"INV-1","total":5,"lines":[]}`, []Column{{"number", "Number"}, {"total", "Total"}}, 1, true},
		{`{"items":[{"id":"a"}]}`, nil, 1, false},
	} {
		v, err := Decode([]byte(x.answer))
		if err != nil {
			t.Fatal(err)
		}
		if g, ok := Table(v, "", x.cols); !ok || len(g.Rows) != x.rows || g.Card != x.card {
			t.Errorf("%s: %+v", x.answer, g)
		}
	}
}

func TestTable(t *testing.T) {
	v, _ := Decode([]byte(`{"items":[{"id":"A","name":"One","x":{"y":2}},{"id":"B","name":"Two"}],"next":null}`))
	g, ok := Table(v, "", nil)
	if !ok || g.Card || len(g.Rows) != 2 || g.Columns[0].Path != "id" {
		t.Error(g, ok)
	}
	g, _ = Table(v, "items", []Column{{"x.y", "Y"}})
	if g.Rows[0][0] != "2" || g.Rows[1][0] != "" {
		t.Error(g)
	}
	one, _ := Decode([]byte(`{"id":"A","lines":[{"a":1}],"total":3}`))
	if g, ok = Table(one, "", nil); !ok || !g.Card {
		t.Error(g, ok)
	}
	if _, ok = Table("text", "", nil); ok {
		t.Error("plain text became a table")
	}
}

func FuzzLine(f *testing.F) {
	f.Add(`/a b="c \" d" e=“x”`)
	f.Fuzz(func(t *testing.T, s string) {
		if l, err := ParseLine(s); err == nil {
			for _, v := range l.Args {
				if strings.ContainsAny(v, "\x00") {
					continue
				}
				back, err := ParseLine("/xx v=" + Quote(v))
				if err != nil || back.Args["v"] != v {
					t.Fatalf("%q came back as %q, %v", v, back.Args["v"], err)
				}
			}
		}
	})
}

func FuzzPath(f *testing.F) {
	f.Add("../x", "a")
	c := Command{Method: "GET", Path: "/a/{x}/b/{y}.json", Fields: []Field{{Name: "x", Wire: "x", In: "path", Type: "text", Required: true}, {Name: "y", Wire: "y", In: "path", Type: "text", Required: true}, {Name: "q", Wire: "q", In: "query", Type: "text"}}}
	f.Fuzz(func(t *testing.T, x, y string) {
		v, bad := Fill(c.Fields, map[string]string{"x": x, "y": y, "q": x}, now)
		if len(bad) > 0 {
			return
		}
		r, err := c.Build("https://h.test/v1", v, "", false)
		if err != nil {
			return
		}
		u, err := url.Parse(r.URL)
		if err != nil || u.Host != "h.test" || strings.Count(u.EscapedPath(), "/") != 5 || u.Query().Get("q") != v["q"] || u.Path != "/v1/a/"+v["x"]+"/b/"+v["y"]+".json" {
			t.Fatalf("%q %q became %s", x, y, r.URL)
		}
	})
}
