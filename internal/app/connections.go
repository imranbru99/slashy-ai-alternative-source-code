package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/imranbru99/slashy-ai-alternative-source-code/internal/action"
	"github.com/imranbru99/slashy-ai-alternative-source-code/internal/openapi"
	"github.com/imranbru99/slashy-ai-alternative-source-code/internal/platform"
)

var signIns = []string{"none", "bearer", "header", "basic", "oauth"}

// within fails when the plan has no room for n more records.
func (s *service) within(ws Row, table, what string, n int64) error {
	lim, ok := s.a.PlanOf(ws).Limits[table]
	if ok && lim >= 0 && s.a.DB.Int("SELECT COUNT(*) FROM "+table+" WHERE workspace_id=?", ws.I("id"))+n > lim {
		return fail("Your plan includes %d %s. Upgrade to add more.", lim, what)
	}
	return nil
}

// checkConnection reads the form of a connection. A secret stays only as long as it goes to the same host.
func (s *service) checkConnection(c *ctx, old Row) (Row, error) {
	b, err := action.Base(c.F("base"))
	if err != nil {
		return nil, told(err)
	}
	r := Row{"name": platform.Trunc(80, c.F("name")), "base": b.String(), "auth": c.F("auth"), "auth_name": "", "auth_user": "", "token_url": "", "scope": ""}
	if old.S("kind") == "practice" {
		r["base"], r["auth"] = old.S("base"), old.S("auth")
	}
	if r.S("name") == "" {
		r["name"] = b.Hostname()
	}
	home := r.S("base")
	switch r.S("auth") {
	case "none", "bearer":
	case "header":
		r["auth_name"] = c.F("auth_name")
		if !action.GoodHeader(r.S("auth_name")) {
			return nil, fail("Write the name of the header that carries the key, for example X-Api-Key.")
		}
	case "oauth":
		t, err := action.Base(c.F("token_url"))
		if err != nil {
			return nil, fail("The address for tokens: %s", err)
		}
		home = t.String()
		r["token_url"], r["scope"] = home, platform.Trunc(300, c.F("scope"))
		fallthrough
	case "basic":
		r["auth_user"] = c.F("auth_user")
		if u := r.S("auth_user"); u == "" || len(u) > 300 || r.S("auth") == "basic" && strings.Contains(u, ":") {
			return nil, fail("Write the user name or the client ID, without a colon.")
		}
	default:
		return nil, fail("Choose a way of signing in.")
	}
	secret := strings.TrimSpace(c.R.FormValue("secret"))
	if len(secret) > 4000 || strings.ContainsFunc(secret, unicode.IsControl) || r.S("auth") != "basic" && strings.ContainsFunc(secret, func(x rune) bool { return x > 126 }) {
		return nil, fail("The secret has characters that cannot be sent.")
	}
	switch {
	case r.S("auth") == "none":
		r["secret"], r["secret_host"] = "", ""
	case secret != "":
		r["secret"], r["secret_host"] = s.a.Seal(secret), action.Host(home)
	case old.S("secret") != "" && old.S("secret_host") == action.Host(home) && old.S("auth") == r.S("auth"):
		r["secret"], r["secret_host"] = old.S("secret"), old.S("secret_host")
	default:
		r["secret"], r["secret_host"] = "", ""
	}
	return r, nil
}

func (s *service) slug(ws int64, name string) string {
	base := strings.Trim(action.Word(name), "-")
	out := base
	for n := 2; s.a.DB.Int("SELECT COUNT(*) FROM connections WHERE workspace_id=? AND slug=?", ws, out) > 0; n++ {
		out = fmt.Sprintf("%s-%d", base, n)
	}
	return out
}

func (s *service) describe(conn int64, d *openapi.Doc) error {
	_, err := s.a.DB.Run("INSERT INTO descriptions(connection_id,title,ops,n,skipped,created_at) VALUES(?,?,?,?,?,?) ON CONFLICT(connection_id) DO UPDATE SET title=excluded.title, ops=excluded.ops, n=excluded.n, skipped=excluded.skipped, created_at=excluded.created_at", conn, d.Title, toJSON(d.Ops), len(d.Ops), d.Skipped, platform.Now())
	return err
}

// upload reads a file or a pasted text.
func upload(c *ctx, field, text string) ([]byte, error) {
	if c.F(text) != "" {
		return []byte(c.F(text)), nil
	}
	f, _, err := c.R.FormFile(field)
	if errors.Is(err, http.ErrMissingFile) || errors.Is(err, http.ErrNotMultipart) {
		return nil, nil
	}
	if err != nil {
		return nil, fail("The file could not be read.")
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, openapi.MaxBytes+1))
	if err != nil {
		return nil, fail("The file could not be read.")
	}
	return b, nil
}

func (s *service) connectionRoutes() {
	a := s.a
	a.Member("GET /app/connections", "viewer", func(c *ctx) error {
		list, err := a.DB.All("SELECT n.*, (SELECT COUNT(*) FROM commands c WHERE c.connection_id=n.id AND c.status='on') AS on_count, (SELECT MAX(sent_at) FROM slips s WHERE s.connection_id=n.id) AS last_used FROM connections n WHERE n.workspace_id=? ORDER BY n.name", c.WSID())
		if err != nil {
			return err
		}
		for _, r := range list {
			r["host"], r["ready"] = hostOnly(r.S("base")), r.S("auth") == "none" || r.S("secret") != ""
			delete(r, "secret")
		}
		return c.Render("connections", Row{"Title": "Connections", "List": list})
	})
	a.Member("GET /app/connections/add", "manager", func(c *ctx) error {
		return c.Render("connection_edit", Row{"Title": "Add a connection", "Rec": Row{"auth": "none"}, "Kinds": signIns})
	})
	a.Member("POST /app/connections", "manager", func(c *ctx) error {
		raw, err := upload(c, "file", "text")
		if err != nil {
			return err
		}
		rec := Row{"name": c.F("name"), "base": c.F("base"), "auth": c.F("auth"), "auth_name": c.F("auth_name"), "auth_user": c.F("auth_user"), "token_url": c.F("token_url"), "scope": c.F("scope")}
		again := func(why string) error {
			return c.Render("connection_edit", Row{"Title": "Add a connection", "Rec": rec, "Kinds": signIns, "Why": why, "Text": string(raw)})
		}
		var d *openapi.Doc
		if len(raw) > 0 {
			if d, err = openapi.Load(raw); err != nil {
				return again(told(err).Error())
			}
			// the file may suggest, the manager decides: empty fields come from it and are shown again
			if rec.S("name") == "" {
				rec["name"] = d.Title
				c.R.Form.Set("name", d.Title)
			}
			if rec.S("base") == "" {
				if d.Base == "" {
					return again("The file names no complete address. Write the address of the other system.")
				}
				rec["base"] = d.Base
				if rec.S("auth") == "" || rec.S("auth") == "none" {
					rec["auth"], rec["auth_name"], rec["token_url"], rec["scope"] = d.SignIn.Kind, d.SignIn.Header, d.SignIn.TokenURL, d.SignIn.Scope
				}
				return c.Render("connection_edit", Row{"Title": "Add a connection", "Rec": rec, "Kinds": signIns, "Text": string(raw), "Found": len(d.Ops)})
			}
		}
		if err := s.within(c.WS, "connections", "connections", 1); err != nil {
			return again(err.Error())
		}
		r, err := s.checkConnection(c, Row{})
		if err != nil {
			return again(err.Error())
		}
		now := platform.Now()
		r["workspace_id"], r["slug"], r["created_by"], r["created_at"], r["updated_at"] = c.WSID(), s.slug(c.WSID(), r.S("name")), c.UID(), now, now
		id, err := a.DB.Insert("connections", r)
		if err != nil {
			return err
		}
		c.Audit("connection.add", r.S("name"))
		if d != nil {
			if err := s.describe(id, d); err != nil {
				return err
			}
			return c.Go(fmt.Sprintf("/app/connections/%d#file", id), fmt.Sprintf("%d operations were read. Choose the few that people should have.", len(d.Ops)))
		}
		return c.Go(fmt.Sprintf("/app/connections/%d", id), "The connection is added. Now describe a command by hand, or read a file.")
	})
	a.Member("GET /app/connections/{id}", "viewer", func(c *ctx) error {
		r, err := a.Record("connections", c.WSID(), c.ID("id"))
		if err != nil {
			return err
		}
		has := r.S("secret") != ""
		delete(r, "secret")
		cmds, err := a.DB.All("SELECT * FROM commands WHERE connection_id=? ORDER BY word", r.I("id"))
		if err != nil {
			return err
		}
		used := map[string]bool{}
		for _, x := range cmds {
			used[x.S("op")] = true
			sh := shapeOf(x)
			x["Method"], x["Where"], x["Open"] = sh.Method, sh.Path, who(c, "person").can(needs(x))
		}
		desc, err := a.DB.One("SELECT * FROM descriptions WHERE connection_id=?", r.I("id"))
		if err != nil {
			return err
		}
		type group struct {
			Name string
			Ops  []openapi.Op
		}
		groups, n := []*group{}, 0
		if c.Can("manager") {
			for _, o := range fromJSON[[]openapi.Op](desc.S("ops")) {
				if used[o.Key] {
					continue
				}
				n++
				i := slices.IndexFunc(groups, func(g *group) bool { return g.Name == o.Group })
				if i < 0 {
					i, groups = len(groups), append(groups, &group{Name: o.Group})
				}
				groups[i].Ops = append(groups[i].Ops, o)
			}
		}
		return c.Render("connection", Row{"Title": r.S("name"), "Rec": r, "Has": has, "Commands": cmds, "Desc": desc, "Groups": groups, "Left": n, "Kinds": signIns, "Host": hostOnly(r.S("base"))})
	})
	a.Member("POST /app/connections/{id}", "manager", func(c *ctx) error {
		old, err := a.Record("connections", c.WSID(), c.ID("id"))
		if err != nil {
			return err
		}
		r, err := s.checkConnection(c, old)
		if err != nil {
			return err
		}
		if old.S("kind") == "practice" {
			r["secret"], r["secret_host"] = old.S("secret"), old.S("secret_host")
		}
		r["status"] = "paused"
		if c.F("on") != "" {
			r["status"] = "active"
		}
		moved := false
		for _, k := range []string{"base", "auth", "auth_name", "auth_user", "token_url", "scope", "secret", "status"} {
			moved = moved || r.S(k) != old.S(k)
		}
		rev := old.I("rev")
		if moved {
			rev++
		}
		if _, err := a.DB.Run("UPDATE connections SET name=?,base=?,auth=?,auth_name=?,auth_user=?,token_url=?,scope=?,secret=?,secret_host=?,status=?,rev=?,updated_at=? WHERE id=? AND workspace_id=?", r.S("name"), r.S("base"), r.S("auth"), r.S("auth_name"), r.S("auth_user"), r.S("token_url"), r.S("scope"), r.S("secret"), r.S("secret_host"), r.S("status"), rev, platform.Now(), old.I("id"), c.WSID()); err != nil {
			return err
		}
		msg := "Saved."
		if moved {
			s.void("connection_id=? AND conn_rev<>?", "The connection was changed after this request was written.", old.I("id"), rev)
			msg = "Saved. Requests that were waiting became invalid, and standing approvals have to be given again."
		}
		if r.S("auth") != "none" && r.S("secret") == "" {
			msg = "Saved. The secret for signing in is missing: it is never taken along to another address. Enter it again."
		}
		c.Audit("connection.change", r.S("name"))
		return c.Go(fmt.Sprintf("/app/connections/%d", old.I("id")), msg)
	})
	a.Member("POST /app/connections/{id}/file", "manager", func(c *ctx) error {
		r, err := a.Record("connections", c.WSID(), c.ID("id"))
		if err != nil {
			return err
		}
		raw, err := upload(c, "file", "text")
		if err != nil {
			return err
		}
		if len(raw) == 0 {
			return fail("Choose a file or paste its text.")
		}
		d, err := openapi.Load(raw)
		if err != nil {
			return told(err)
		}
		if err := s.describe(r.I("id"), d); err != nil {
			return err
		}
		now := map[string]string{}
		for _, o := range d.Ops {
			now[o.Key] = toJSON(o.Command)
		}
		gone := []string{}
		cmds, err := a.DB.All("SELECT word, op FROM commands WHERE connection_id=? AND op<>'' ORDER BY word", r.I("id"))
		if err != nil {
			return err
		}
		for _, x := range cmds {
			if now[x.S("op")] == "" {
				gone = append(gone, "/"+x.S("word"))
			}
		}
		msg := fmt.Sprintf("%d operations were read. Commands that exist were not touched.", len(d.Ops))
		if len(gone) > 0 {
			msg += " The file no longer describes " + strings.Join(gone[:min(6, len(gone))], ", ") + ". Look at them."
		}
		c.Audit("connection.file", r.S("name"))
		return c.Go(fmt.Sprintf("/app/connections/%d#file", r.I("id")), msg)
	})
	a.Member("POST /app/connections/{id}/offer", "manager", func(c *ctx) error {
		r, err := a.Record("connections", c.WSID(), c.ID("id"))
		if err != nil {
			return err
		}
		if err := c.R.ParseForm(); err != nil {
			return fail("The form could not be read.")
		}
		want := c.R.PostForm["op"]
		if len(want) == 0 {
			return fail("Choose at least one operation.")
		}
		if err := s.within(c.WS, "commands", "commands", int64(len(want))); err != nil {
			return err
		}
		desc, err := a.DB.One("SELECT ops FROM descriptions WHERE connection_id=?", r.I("id"))
		if err != nil {
			return err
		}
		n := 0
		for _, o := range fromJSON[[]openapi.Op](desc.S("ops")) {
			if o.Problem != "" || !slices.Contains(want, o.Key) || a.DB.Int("SELECT COUNT(*) FROM commands WHERE connection_id=? AND op=?", r.I("id"), o.Key) > 0 {
				continue
			}
			if _, err := s.offer(c.WSID(), c.UID(), r.I("id"), o); err != nil {
				return err
			}
			n++
		}
		c.Audit("commands.offer", fmt.Sprintf("%d from %s", n, r.S("name")))
		return c.Go(fmt.Sprintf("/app/connections/%d", r.I("id")), fmt.Sprintf("%d commands are ready. Give them words that your team uses.", n))
	})
	a.Member("POST /app/connections/{id}/try", "manager", func(c *ctx) error {
		r, err := a.Record("connections", c.WSID(), c.ID("id"))
		if err != nil {
			return err
		}
		if !a.Allow(fmt.Sprintf("try:%d", c.WSID()), 20, time.Minute) {
			return fail("Too many tries in one minute. Wait a moment.")
		}
		back := fmt.Sprintf("/app/connections/%d", r.I("id"))
		x, cancel := context.WithTimeout(context.Background(), patience)
		defer cancel()
		rq := action.Request{Method: "GET", URL: r.S("base"), Headers: []action.Header{{Name: "Accept", Value: "application/json"}}}
		o := s.send(x, r, Row{"request": a.Seal(toJSON(rq)), "change": int64(0)})
		if o.code == 0 {
			return c.Fail(back, o.text)
		}
		if o.code == 401 || o.code == 403 {
			return c.Fail(back, fmt.Sprintf("The other system is there, but it did not accept the sign-in (%d).", o.code))
		}
		return c.Go(back, fmt.Sprintf("The other system is there and answered with %d. Whether your sign-in works shows with the first reading command.", o.code))
	})
	a.Member("POST /app/connections/{id}/delete", "manager", func(c *ctx) error {
		r, err := a.Record("connections", c.WSID(), c.ID("id"))
		if err != nil {
			return err
		}
		if n := a.DB.Int("SELECT COUNT(*) FROM slips WHERE connection_id=? AND status='sending'", r.I("id")); n > 0 {
			return fail("A request is on its way right now. Try again in a moment.")
		}
		s.void("connection_id=?", "The connection was deleted.", r.I("id"))
		if _, err := a.DB.Run("DELETE FROM connections WHERE id=? AND workspace_id=?", r.I("id"), c.WSID()); err != nil {
			return err
		}
		c.Audit("connection.delete", r.S("name"))
		return c.Go("/app/connections", "The connection, its secret and its commands are deleted. The log stays.")
	})
	s.portRoutes()
}

func hostOnly(s string) string {
	u, err := url.Parse(s)
	if err != nil {
		return ""
	}
	return u.Host
}

// parcel is a connection as a file. It has no field for a secret.
type parcel struct {
	Format     string         `json:"format"`
	Name       string         `json:"name"`
	Base       string         `json:"base"`
	SignIn     openapi.SignIn `json:"sign_in"`
	User       string         `json:"user,omitempty"`
	Commands   []packed       `json:"commands"`
	ExportedAt string         `json:"exported_at"`
}

type packed struct {
	Word    string            `json:"word"`
	Title   string            `json:"title"`
	Help    string            `json:"help,omitempty"`
	Change  bool              `json:"change"`
	Risky   bool              `json:"risky,omitempty"`
	Role    string            `json:"role"`
	Shape   action.Command    `json:"request"`
	Rows    string            `json:"rows,omitempty"`
	Columns []action.Column   `json:"columns,omitempty"`
	Undo    string            `json:"undo,omitempty"`
	UndoMap map[string]string `json:"undo_values,omitempty"`
	Amount  string            `json:"amount_field,omitempty"`
}

const parcelFormat = "countersign-connection-1"

func (s *service) portRoutes() {
	a := s.a
	a.Member("GET /app/connections/{id}/export", "manager", func(c *ctx) error {
		r, err := a.Record("connections", c.WSID(), c.ID("id"))
		if err != nil {
			return err
		}
		p := parcel{Format: parcelFormat, Name: r.S("name"), Base: r.S("base"), User: r.S("auth_user"), ExportedAt: time.Now().UTC().Format(time.RFC3339), SignIn: openapi.SignIn{Kind: r.S("auth"), Header: r.S("auth_name"), TokenURL: r.S("token_url"), Scope: r.S("scope")}}
		cmds, err := a.DB.All("SELECT c.*, u.word AS undo_word FROM commands c LEFT JOIN commands u ON u.id=c.undo_id AND u.connection_id=c.connection_id WHERE c.connection_id=? ORDER BY c.word", r.I("id"))
		if err != nil {
			return err
		}
		for _, x := range cmds {
			sh := shapeOf(x)
			for i := range sh.Fields {
				if sh.Fields[i].Hidden { // a fixed hidden value can be a secret of its own
					sh.Fields[i].Default = ""
				}
			}
			p.Commands = append(p.Commands, packed{Word: x.S("word"), Title: x.S("title"), Help: x.S("help"), Change: x.B("change"), Risky: x.B("risky"), Role: x.S("role"), Shape: sh, Rows: x.S("answer_rows"), Columns: fromJSON[[]action.Column](x.S("answer_cols")), Undo: x.S("undo_word"), UndoMap: fromJSON[map[string]string](x.S("undo_map")), Amount: x.S("amount_field")})
		}
		c.Audit("connection.export", r.S("name"))
		c.W.Header().Set("Content-Type", "application/json")
		c.W.Header().Set("Content-Disposition", `attachment; filename="`+r.S("slug")+`.json"`)
		_, err = c.W.Write([]byte(toJSON(p)))
		return err
	})
	a.Member("POST /app/connections/import", "manager", func(c *ctx) error {
		raw, err := upload(c, "file", "text")
		if err != nil {
			return err
		}
		v, err := action.Decode(raw)
		if m, _ := v.(map[string]any); err != nil || m["format"] != parcelFormat {
			return fail("This is not an exported connection.")
		}
		p := fromJSON[parcel](string(raw))
		b, err := action.Base(p.Base)
		if err != nil {
			return told(err)
		}
		if !slices.Contains(signIns, p.SignIn.Kind) || p.SignIn.Kind == "header" && !action.GoodHeader(p.SignIn.Header) {
			return fail("The file has a way of signing in that is not known here.")
		}
		if p.SignIn.Kind == "oauth" {
			if _, err := action.Base(p.SignIn.TokenURL); err != nil {
				return fail("The address for tokens in the file cannot be used.")
			}
		}
		if len(p.Commands) > 300 {
			return fail("The file has more than 300 commands.")
		}
		if err := errors.Join(s.within(c.WS, "connections", "connections", 1), s.within(c.WS, "commands", "commands", int64(len(p.Commands)))); err != nil {
			return fail("%s", strings.Split(err.Error(), "\n")[0])
		}
		named := map[string]bool{}
		for _, x := range p.Commands { // everything is checked before anything is written
			if named[x.Word] {
				return fail("The file has /%s twice.", platform.Trunc(40, x.Word))
			}
			named[x.Word] = true
			if err := x.Shape.Check(); err != nil {
				return fail("/%s: %s", platform.Trunc(40, x.Word), err)
			}
			if !action.GoodWord(x.Word) || !slices.Contains([]string{"viewer", "editor", "manager"}, x.Role) {
				return fail("The command “%s” in the file cannot be used.", platform.Trunc(40, x.Word))
			}
		}
		now, name := platform.Now(), platform.Trunc(80, action.Plain(p.Name, 80))
		if name == "" {
			name = b.Hostname()
		}
		id, err := a.DB.Insert("connections", Row{"workspace_id": c.WSID(), "name": name, "slug": s.slug(c.WSID(), name), "base": b.String(), "auth": p.SignIn.Kind, "auth_name": p.SignIn.Header, "auth_user": platform.Trunc(300, p.User), "token_url": p.SignIn.TokenURL, "scope": platform.Trunc(300, p.SignIn.Scope), "status": "paused", "created_by": c.UID(), "created_at": now, "updated_at": now})
		if err != nil {
			return err
		}
		ids := map[string]int64{}
		words, taken := map[string]string{}, map[string]bool{}
		for _, x := range p.Commands {
			w := s.wordFor(c.WSID(), x.Word)
			for n := 2; taken[w]; n++ {
				w = s.wordFor(c.WSID(), fmt.Sprintf("%.30s-%d", strings.TrimRight(x.Word, "-"), n))
			}
			words[x.Word], taken[w] = w, true
		}
		for _, x := range p.Commands {
			word := words[x.Word]
			for i, f := range x.Shape.Fields { // a word may be another one here, and choices only come from the same file
				if f.Lookup.Word == "" {
					continue
				}
				if x.Shape.Fields[i].Lookup.Word = words[f.Lookup.Word]; words[f.Lookup.Word] == "" {
					x.Shape.Fields[i].Lookup, x.Shape.Fields[i].Type = action.Lookup{}, "text"
				}
			}
			// what changes something says so here, whatever the file says
			change := x.Change || x.Shape.Method != "GET"
			n, err := a.DB.Insert("commands", Row{"workspace_id": c.WSID(), "connection_id": id, "word": word, "title": platform.Trunc(100, action.Plain(x.Title, 100)), "help": platform.Trunc(500, action.Plain(x.Help, 500)), "change": b2i(change), "risky": b2i(x.Risky && change), "role": x.Role, "shape": toJSON(x.Shape), "answer_rows": platform.Trunc(200, x.Rows), "answer_cols": toJSON(x.Columns[:min(12, len(x.Columns))]), "undo_map": toJSON(x.UndoMap), "amount_field": amountField(x.Shape, x.Amount), "created_by": c.UID(), "created_at": now, "updated_at": now})
			if err != nil {
				return err
			}
			ids[x.Word] = n
		}
		for _, x := range p.Commands {
			if x.Undo != "" && ids[x.Undo] > 0 {
				if _, err := a.DB.Run("UPDATE commands SET undo_id=? WHERE id=?", ids[x.Undo], ids[x.Word]); err != nil {
					return err
				}
			}
		}
		c.Audit("connection.import", name)
		return c.Go(fmt.Sprintf("/app/connections/%d", id), "The connection is here and paused. The file has no secrets: check the address, enter the secret and switch it on.")
	})
}

func b2i(b bool) int64 {
	if b {
		return 1
	}
	return 0
}
