package app

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/imranbru99/slashy-ai-alternative-source-code/internal/action"
	"github.com/imranbru99/slashy-ai-alternative-source-code/internal/openapi"
	"github.com/imranbru99/slashy-ai-alternative-source-code/internal/platform"
)

// wordFor finds a free word that is close to the wanted one.
func (s *service) wordFor(ws int64, w string) string {
	if !action.GoodWord(w) {
		w = action.Word(w)
	}
	out := w
	for n := 2; s.freeWord(ws, out, "", 0) != nil; n++ {
		out = platform.Trunc(34, w)
		out = strings.TrimRight(strings.TrimSuffix(out, "…"), "-") + "-" + strconv.Itoa(n)
	}
	return out
}

// offer makes a command out of an operation. Deleting always starts with a second person.
func (s *service) offer(ws, uid, conn int64, o openapi.Op) (int64, error) {
	if err := o.Command.Check(); err != nil {
		return 0, told(err)
	}
	now, change := platform.Now(), o.Command.Method != "GET"
	role := "viewer"
	if change {
		role = "editor"
	}
	return s.a.DB.Insert("commands", Row{"workspace_id": ws, "connection_id": conn, "op": o.Key, "word": s.wordFor(ws, o.Word), "title": o.Title, "help": o.Help, "change": b2i(change), "risky": b2i(o.Command.Method == "DELETE"), "role": role, "shape": toJSON(o.Command), "created_by": uid, "created_at": now, "updated_at": now})
}

// readColumns reads "path = Label" lines, or the same with commas between them.
func readColumns(s string) []action.Column {
	out := []action.Column{}
	for _, l := range strings.FieldsFunc(s, func(r rune) bool { return r == '\n' || r == ',' }) {
		p, label, ok := strings.Cut(l, "=")
		if p = strings.TrimSpace(p); p == "" || len(p) > 200 || len(out) == 12 {
			continue
		}
		if !ok || strings.TrimSpace(label) == "" {
			label = action.Label(p)
		}
		out = append(out, action.Column{Path: p, Label: platform.Trunc(40, strings.TrimSpace(label))})
	}
	return out
}

func writeColumns(cs []action.Column) string {
	out := []string{}
	for _, c := range cs {
		out = append(out, c.Path+" = "+c.Label)
	}
	return strings.Join(out, "\n")
}

// readPairs reads "field = answer.id" lines.
func readPairs(s string) map[string]string {
	out := map[string]string{}
	for _, l := range strings.FieldsFunc(s, func(r rune) bool { return r == '\n' || r == ',' }) {
		if k, v, ok := strings.Cut(l, "="); ok && strings.TrimSpace(k) != "" {
			out[strings.TrimSpace(k)] = strings.TrimSpace(v)
		}
	}
	return out
}

func writePairs(m map[string]string) string {
	out := []string{}
	for k, v := range m {
		out = append(out, k+" = "+v)
	}
	slices.Sort(out)
	return strings.Join(out, "\n")
}

func readChoices(s string) []action.Choice {
	out := []action.Choice{}
	for _, l := range strings.FieldsFunc(s, func(r rune) bool { return r == '\n' || r == ',' }) {
		v, label, ok := strings.Cut(l, "=")
		if v = strings.TrimSpace(v); v == "" || len(v) > 200 || len(out) == 300 {
			continue
		}
		if !ok || strings.TrimSpace(label) == "" {
			label = v
		}
		out = append(out, action.Choice{Value: v, Label: platform.Trunc(120, strings.TrimSpace(label))})
	}
	return out
}

func writeChoices(cs []action.Choice) string {
	out := []string{}
	for _, c := range cs {
		if c.Label == c.Value {
			out = append(out, c.Value)
		} else {
			out = append(out, c.Value+" = "+c.Label)
		}
	}
	return strings.Join(out, "\n")
}

func amountField(sh action.Command, name string) string {
	for _, f := range sh.Fields {
		if f.Name == name && (f.Type == "number" || f.Type == "integer") && !f.Hidden {
			return name
		}
	}
	return ""
}

// readShape reads the request and its fields from the form of a command.
func readShape(c *ctx, old action.Command) (action.Command, error) {
	sh := action.Command{Method: strings.ToUpper(c.F("method")), Path: c.F("path"), Body: c.F("body"), Idem: c.F("idem")}
	n, _ := strconv.Atoi(c.F("fields"))
	for i := range min(max(n, 0), action.MaxFields+5) {
		get := func(k string) string { return c.F(fmt.Sprintf("f%d_%s", i, k)) }
		if get("name") == "" || get("drop") != "" {
			continue
		}
		f := action.Field{}
		if j := slices.IndexFunc(old.Fields, func(x action.Field) bool { return x.Name == get("was") }); j >= 0 && get("was") != "" {
			f = old.Fields[j] // limits and patterns that came with the file
		}
		kind := f.Type
		f.Name, f.Label, f.Help, f.In, f.Type = strings.ToLower(get("name")), platform.Trunc(80, get("label")), platform.Trunc(300, get("help")), get("in"), get("type")
		if f.Type != kind {
			f.Min, f.Max, f.Pattern, f.MaxLen = "", "", "", 0
		}
		if f.Label == "" {
			f.Label = action.Label(f.Name)
		}
		f.Path, f.Wire = nil, get("wire")
		if f.Wire == "" {
			f.Wire = f.Name
		}
		if f.In == "body" && strings.Contains(f.Wire, ">") {
			for _, k := range strings.Split(f.Wire, ">") {
				if k = strings.TrimSpace(k); k == "" {
					return sh, fail("The place of %s in the body has an empty step.", f.Name)
				}
				f.Path = append(f.Path, k)
			}
			f.Wire = f.Path[len(f.Path)-1]
		}
		f.Default, f.Required, f.Fixed, f.Hidden = get("default"), get("required") != "", get("fixed") != "", get("hidden") != ""
		if f.Hidden && f.Default == "" && get("forget") == "" { // a hidden default is not shown, so an empty field means: as before
			f.Default = hiddenDefault(old, get("was"))
		}
		f.Choices, f.Lookup = readChoices(get("choices")), action.Lookup{}
		if w := strings.TrimPrefix(strings.ToLower(get("look_word")), "/"); w != "" {
			f.Lookup = action.Lookup{Word: w, Value: platform.Trunc(200, get("look_value")), Label: platform.Trunc(200, get("look_label"))}
			f.Type = "choice"
			if f.Lookup.Value == "" {
				return sh, fail("Say which value of /%s belongs in %s, for example id.", w, f.Name)
			}
			if f.Lookup.Label == "" {
				f.Lookup.Label = f.Lookup.Value
			}
		}
		sh.Fields = append(sh.Fields, f)
	}
	return sh, told(sh.Check())
}

func hiddenDefault(old action.Command, name string) string {
	for _, f := range old.Fields {
		if f.Name == name && f.Hidden {
			return f.Default
		}
	}
	return ""
}

func (s *service) commandRoutes() {
	a := s.a
	form := func(c *ctx, r Row, sh action.Command, why string) error {
		conn, err := a.Record("connections", c.WSID(), r.I("connection_id"))
		if err != nil {
			return err
		}
		others, err := a.DB.All("SELECT id, word, title, change FROM commands WHERE workspace_id=? ORDER BY word", c.WSID())
		if err != nil {
			return err
		}
		type line struct {
			action.Field
			N             int
			Place, Values string
			Secret        bool // a hidden default exists and is not shown
		}
		lines := []line{}
		for _, f := range sh.Fields {
			l := line{Field: f, N: len(lines), Place: f.Wire, Values: writeChoices(f.Choices)}
			if len(f.Path) > 0 {
				l.Place = strings.Join(f.Path, " > ")
			}
			if f.Hidden && f.Default != "" {
				l.Secret, l.Default = true, ""
			}
			lines = append(lines, l)
		}
		for range 3 {
			lines = append(lines, line{N: len(lines), Field: action.Field{Type: "text", In: "body"}})
		}
		return c.Render("command_edit", Row{"Title": "Change /" + r.S("word"), "Rec": r, "Shape": sh, "Lines": lines, "Conn": conn.S("name"), "ConnID": conn.I("id"), "Why": why, "Others": others, "Types": action.Types, "Methods": []string{"GET", "POST", "PUT", "PATCH", "DELETE"}, "Places": []string{"path", "query", "header", "body"},
			"Cols": writeColumns(fromJSON[[]action.Column](r.S("answer_cols"))), "Back": writePairs(fromJSON[map[string]string](r.S("undo_map")))})
	}
	a.Member("GET /app/commands/{id}/edit", "manager", func(c *ctx) error {
		r, err := a.Record("commands", c.WSID(), c.ID("id"))
		if err != nil {
			return err
		}
		return form(c, r, shapeOf(r), "")
	})
	a.Member("POST /app/connections/{id}/command", "manager", func(c *ctx) error {
		conn, err := a.Record("connections", c.WSID(), c.ID("id"))
		if err != nil {
			return err
		}
		if err := s.within(c.WS, "commands", "commands", 1); err != nil {
			return err
		}
		word := strings.TrimPrefix(strings.ToLower(c.F("word")), "/")
		if err := s.freeWord(c.WSID(), word, "commands", 0); err != nil {
			return err
		}
		sh := action.Command{Method: strings.ToUpper(c.F("method")), Path: c.F("path")}
		if slices.Contains([]string{"POST", "PUT", "PATCH"}, sh.Method) {
			sh.Body = "json"
		}
		for _, m := range strings.Split(sh.Path, "{")[1:] { // the places in the path become fields
			w, _, ok := strings.Cut(m, "}")
			if !ok || w == "" {
				continue
			}
			sh.Fields = append(sh.Fields, action.Field{Name: action.Name(w), Label: action.Label(w), In: "path", Wire: w, Type: "text", Required: true})
		}
		o := openapi.Op{Word: word, Title: platform.Trunc(100, c.F("title")), Command: sh}
		if o.Title == "" {
			o.Title = action.Label(word)
		}
		id, err := s.offer(c.WSID(), c.UID(), conn.I("id"), o)
		if err != nil {
			return err
		}
		c.Audit("command.add", "/"+word)
		return c.Go(fmt.Sprintf("/app/commands/%d/edit", id), "The command is here. Add its fields and say what to show of the answer.")
	})
	a.Member("POST /app/commands/{id}", "manager", func(c *ctx) error {
		old, err := a.Record("commands", c.WSID(), c.ID("id"))
		if err != nil {
			return err
		}
		if err := c.R.ParseForm(); err != nil {
			return fail("The form could not be read.")
		}
		was := shapeOf(old)
		sh, bad := readShape(c, was)
		r := Row{"id": old.I("id"), "connection_id": old.I("connection_id"), "op": old.S("op"), "word": strings.TrimPrefix(strings.ToLower(c.F("word")), "/"), "title": platform.Trunc(100, c.F("title")), "help": platform.Trunc(500, c.F("help")), "role": c.F("role"), "status": onOff(c.F("on")),
			"change": b2i(c.F("change") != ""), "risky": b2i(c.F("risky") != ""), "answer_rows": platform.Trunc(200, c.F("rows")), "answer_cols": toJSON(readColumns(c.F("cols"))), "undo_id": int64(0), "undo_map": toJSON(readPairs(c.F("undo_map"))), "amount_field": amountField(sh, c.F("amount_field"))}
		if bad == nil {
			bad = s.checkCommand(c, r, sh)
		}
		if bad != nil {
			return form(c, r, sh, bad.Error())
		}
		moved := toJSON(sh) != toJSON(was) || r.I("change") != old.I("change") || r.I("risky") != old.I("risky") || r.S("amount_field") != old.S("amount_field") || r.S("status") != old.S("status") || r.S("role") != old.S("role")
		rev := old.I("rev")
		if moved {
			rev++
		}
		if _, err := a.DB.Run("UPDATE commands SET word=?,title=?,help=?,role=?,status=?,change=?,risky=?,shape=?,answer_rows=?,answer_cols=?,undo_id=?,undo_map=?,amount_field=?,rev=?,updated_at=? WHERE id=? AND workspace_id=?", r.S("word"), r.S("title"), r.S("help"), r.S("role"), r.S("status"), r.I("change"), r.I("risky"), toJSON(sh), r.S("answer_rows"), r.S("answer_cols"), r.I("undo_id"), r.S("undo_map"), r.S("amount_field"), rev, platform.Now(), old.I("id"), c.WSID()); err != nil {
			return err
		}
		msg := "/" + r.S("word") + " is saved."
		if moved {
			s.void("command_id=? AND cmd_rev<>?", "The command was changed after this request was written.", old.I("id"), rev)
			if old.B("change") {
				msg += " Requests that were waiting became invalid, and standing approvals have to be given again."
			}
		}
		c.Audit("command.change", "/"+r.S("word"))
		return c.Go(fmt.Sprintf("/app/commands/%d/edit", old.I("id")), msg)
	})
	a.Member("POST /app/commands/{id}/delete", "manager", func(c *ctx) error {
		r, err := a.Record("commands", c.WSID(), c.ID("id"))
		if err != nil {
			return err
		}
		s.void("command_id=?", "The command was deleted.", r.I("id"))
		if _, err := a.DB.Run("DELETE FROM commands WHERE id=? AND workspace_id=?", r.I("id"), c.WSID()); err != nil {
			return err
		}
		_, _ = a.DB.Run("UPDATE commands SET undo_id=0 WHERE undo_id=? AND workspace_id=?", r.I("id"), c.WSID())
		c.Audit("command.delete", "/"+r.S("word"))
		return c.Go(fmt.Sprintf("/app/connections/%d", r.I("connection_id")), "/"+r.S("word")+" is deleted. The log stays.")
	})
}

// checkCommand looks at the parts of a command that refer to other commands.
func (s *service) checkCommand(c *ctx, r Row, sh action.Command) error {
	ws := c.WSID()
	if err := s.freeWord(ws, r.S("word"), "commands", r.I("id")); err != nil {
		return err
	}
	if !slices.Contains([]string{"viewer", "editor", "manager"}, r.S("role")) {
		return fail("Choose who may use the command.")
	}
	if r.S("title") == "" {
		r["title"] = action.Label(r.S("word"))
	}
	if !r.B("change") && sh.Method != "GET" && sh.Method != "POST" {
		return fail("%s always changes something. Only GET and POST can be marked as reading.", sh.Method)
	}
	if !r.B("change") {
		r["risky"] = int64(0)
	}
	for _, f := range sh.Fields {
		if f.Lookup.Word == "" {
			continue
		}
		l, _, err := s.command(ws, f.Lookup.Word)
		if err != nil {
			return fail("The choices of %s come from /%s, which does not exist.", f.Name, platform.Trunc(40, f.Lookup.Word))
		}
		if l.B("change") || l.I("id") == r.I("id") {
			return fail("The choices of %s have to come from another command that only reads.", f.Name)
		}
	}
	if w := strings.TrimPrefix(c.F("undo"), "/"); w != "" {
		u, _, err := s.command(ws, w)
		if err != nil || !u.B("change") {
			return fail("The opposite has to be another command that changes something.")
		}
		for k, v := range fromJSON[map[string]string](r.S("undo_map")) {
			if !slices.ContainsFunc(shapeOf(u).Fields, func(f action.Field) bool { return f.Name == k }) {
				return fail("/%s has no field %s.", w, platform.Trunc(40, k))
			}
			if !strings.HasPrefix(v, "answer.") && !strings.HasPrefix(v, "input.") {
				return fail("Write %s = answer.id for a value of the answer, or %s = input.name for a value that was given.", k, k)
			}
		}
		r["undo_id"] = u.I("id")
	}
	return nil
}
