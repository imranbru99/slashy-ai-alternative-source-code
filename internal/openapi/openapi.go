package openapi

import (
	"encoding/json"
	"net/url"
	"slices"
	"strings"

	"github.com/imranbru99/slashy-ai-alternative-source-code/internal/action"
)

// Op is one operation of the file as a command that a manager can offer.
type Op struct {
	Key     string         `json:"key"` // method and path, unique in a file
	Word    string         `json:"word"`
	Title   string         `json:"title"`
	Help    string         `json:"help"`
	Group   string         `json:"group"`
	Command action.Command `json:"command"`
	Problem string         `json:"problem,omitempty"` // why it cannot be offered
	Notes   []string       `json:"notes,omitempty"`
}

// SignIn is the way of signing in that the file asks for.
type SignIn struct {
	Kind     string `json:"kind"` // none, bearer, header, basic, oauth
	Header   string `json:"header,omitempty"`
	TokenURL string `json:"token_url,omitempty"`
	Scope    string `json:"scope,omitempty"`
}

// Doc is what was found in a file.
type Doc struct {
	Title   string
	Base    string
	SignIn  SignIn
	Ops     []Op
	Skipped int // operations beyond the limit
}

type loader struct {
	root  *obj
	steps int
}

const maxSteps = 400000

// Load reads a file.
func Load(b []byte) (*Doc, error) {
	root, err := parse(b)
	if err != nil {
		return nil, err
	}
	switch v := root.str("openapi"); {
	case root.get("swagger") != nil:
		return nil, problem("This file uses version 2 of the format, once called Swagger. Convert it to OpenAPI 3 first.")
	case !strings.HasPrefix(v, "3."):
		return nil, problem("This is not an OpenAPI 3 file: the line “openapi: 3.…” is missing.")
	}
	l := &loader{root: root}
	d := &Doc{Title: clean(root.obj("info").str("title"), 80), Base: l.server(root), SignIn: l.signIn()}
	paths := root.obj("paths")
	if paths == nil || len(paths.keys) == 0 {
		return nil, problem("The file describes no paths.")
	}
	words := map[string]bool{}
	for _, p := range paths.keys {
		item, why := l.deref(paths.get(p))
		if item == nil {
			d.Ops = append(d.Ops, Op{Key: "GET " + clip(p, 200), Title: clip(p, 80), Problem: why})
			continue
		}
		for _, m := range []string{"get", "post", "put", "patch", "delete"} {
			o := item.obj(m)
			if o == nil {
				continue
			}
			if len(d.Ops) >= maxOps {
				d.Skipped++
				continue
			}
			op := l.op(strings.ToUpper(m), p, item, o)
			for n, w := 2, op.Word; words[op.Word]; n++ {
				op.Word = clipWord(w, n)
			}
			words[op.Word] = true
			d.Ops = append(d.Ops, op)
			if l.steps > maxSteps {
				return nil, problem("The parts of this file refer to each other so often that reading it was stopped.")
			}
		}
	}
	return d, nil
}

func clipWord(w string, n int) string {
	s := "-" + json.Number(itoa(n)).String()
	if len(w)+len(s) > 40 {
		w = strings.TrimRight(w[:40-len(s)], "-")
	}
	return w + s
}

func itoa(n int) string { b, _ := json.Marshal(n); return string(b) }

func clean(s string, n int) string {
	return clip(strings.Join(strings.Fields(action.Plain(s, n*4)), " "), n)
}

func (l *loader) server(root *obj) string {
	list, _ := root.get("servers").([]any)
	for _, x := range list {
		s, _ := x.(*obj)
		u := s.str("url")
		if vars := s.obj("variables"); vars != nil {
			for _, k := range vars.keys {
				u = strings.ReplaceAll(u, "{"+k+"}", vars.obj(k).str("default"))
			}
		}
		if b, err := action.Base(u); err == nil {
			return b.String()
		}
	}
	return ""
}

func (l *loader) signIn() SignIn {
	schemes := l.root.obj("components").obj("securitySchemes")
	if schemes == nil {
		return SignIn{Kind: "none"}
	}
	for _, k := range schemes.keys {
		s, _ := l.deref(schemes.get(k))
		switch strings.ToLower(s.str("type")) {
		case "http":
			switch strings.ToLower(s.str("scheme")) {
			case "bearer":
				return SignIn{Kind: "bearer"}
			case "basic":
				return SignIn{Kind: "basic"}
			}
		case "apikey":
			if n := s.str("name"); s.str("in") == "header" && action.GoodHeader(n) {
				return SignIn{Kind: "header", Header: n}
			}
		case "oauth2":
			if f := s.obj("flows").obj("clientCredentials"); f != nil {
				out := SignIn{Kind: "oauth"}
				if u, err := url.Parse(f.str("tokenUrl")); err == nil && (u.Scheme == "https" || u.Scheme == "http") && u.User == nil {
					out.TokenURL = clip(u.String(), 400)
				}
				if sc := f.obj("scopes"); sc != nil {
					out.Scope = clip(strings.Join(sc.keys, " "), 300)
				}
				return out
			}
		}
	}
	return SignIn{Kind: "none"}
}

// deref follows references inside of the file. Nothing outside of it is ever opened.
func (l *loader) deref(v any) (*obj, string) {
	seen := map[string]bool{}
	for {
		l.steps++
		o, ok := v.(*obj)
		if !ok {
			return nil, "A part of the description is missing."
		}
		ref, has := o.get("$ref").(string)
		if !has {
			return o, ""
		}
		if !strings.HasPrefix(ref, "#/") {
			return nil, "It refers to another file (" + clip(ref, 80) + "). Other files are never opened. Put everything in one file first."
		}
		if seen[ref] || len(seen) > 30 {
			return nil, "It refers to itself without end."
		}
		seen[ref] = true
		var at any = l.root
		for _, k := range strings.Split(ref[2:], "/") {
			if u, err := url.PathUnescape(k); err == nil {
				k = u
			}
			k = strings.ReplaceAll(strings.ReplaceAll(k, "~1", "/"), "~0", "~")
			m, _ := at.(*obj)
			at = m.get(k)
		}
		if at == nil {
			return nil, "It refers to " + clip(ref, 80) + ", which does not exist in the file."
		}
		v = at
	}
}

func (l *loader) op(method, path string, item, o *obj) Op {
	title := clean(o.str("summary"), 80)
	id := o.str("operationId")
	if id == "" {
		id = title
	}
	if id == "" {
		id = strings.ToLower(method) + " " + strings.NewReplacer("{", "", "}", "").Replace(path)
	}
	if title == "" {
		title = action.Label(id)
	}
	op := Op{Key: method + " " + path, Word: action.Word(id), Title: title, Help: clean(o.str("description"), 300), Command: action.Command{Method: method, Path: path}}
	if tags, _ := o.get("tags").([]any); len(tags) > 0 {
		if t, ok := tags[0].(string); ok {
			op.Group = clean(t, 40)
		}
	}
	if len(op.Key) > 400 {
		op.Problem = "Its path is too long."
		return op
	}
	params := map[string]*obj{}
	order := []string{}
	for _, src := range []*obj{item, o} {
		list, _ := src.get("parameters").([]any)
		for _, x := range list {
			p, why := l.deref(x)
			if p == nil {
				op.Problem = why
				return op
			}
			k := p.str("in") + " " + p.str("name")
			if _, ok := params[k]; !ok {
				order = append(order, k)
			}
			params[k] = p
		}
	}
	for _, k := range order {
		p := params[k]
		in, name := p.str("in"), p.str("name")
		if in == "header" && slices.ContainsFunc([]string{"accept", "content-type", "authorization"}, func(s string) bool { return strings.EqualFold(s, name) }) {
			continue // the format says that these are ignored
		}
		if in == "header" && isIdem(name) {
			op.Command.Idem = name
			op.Notes = append(op.Notes, "Each sending gets a key of its own in the header "+name+".")
			continue
		}
		need := p.yes("required")
		switch {
		case in == "cookie":
			if need {
				op.Problem = "It needs a cookie, which is not supported."
				return op
			}
			continue
		case in == "header" && !action.GoodHeader(name):
			if need {
				op.Problem = "It needs the header " + clip(name, 40) + ", which a command may not set."
				return op
			}
			continue
		}
		s, _ := l.deref(p.get("schema"))
		if s == nil {
			if need {
				op.Problem = "The value " + clip(name, 40) + " is described in a way that is not supported."
				return op
			}
			continue
		}
		f := l.field(s, []string{name}, need)
		f.In, f.Wire, f.Path = in, name, nil
		if f.Type == "json" {
			if need {
				op.Problem = "The value " + clip(name, 40) + " is a whole object, which is not supported here."
				return op
			}
			continue
		}
		if d := clean(p.str("description"), 200); d != "" {
			f.Help = d
		}
		if e, ok := p.get("explode").(bool); f.Type == "list" && (in != "query" || ok && !e || p.str("style") != "" && p.str("style") != "form") {
			f.Joined = true
		}
		op.Command.Fields = append(op.Command.Fields, f)
	}
	if o.get("requestBody") != nil && method != "GET" {
		if why := l.body(&op, o.get("requestBody")); why != "" {
			op.Problem = why
			return op
		}
	}
	unique(op.Command.Fields)
	if len(op.Command.Fields) > action.MaxFields {
		op.Problem = "It has more than 60 values."
		return op
	}
	// what people must give comes first, in the order of the file
	slices.SortStableFunc(op.Command.Fields, func(a, b action.Field) int {
		if a.Required == b.Required {
			return 0
		}
		if a.Required {
			return -1
		}
		return 1
	})
	if err := op.Command.Check(); err != nil {
		op.Problem = err.Error()
	}
	return op
}

func isIdem(n string) bool {
	return strings.EqualFold(n, "Idempotency-Key") || strings.EqualFold(n, "X-Idempotency-Key")
}

func (l *loader) body(op *Op, v any) string {
	b, why := l.deref(v)
	if b == nil {
		return why
	}
	content := b.obj("content")
	if content == nil {
		return ""
	}
	pick, kind := "", ""
	for _, k := range content.keys {
		t := strings.ToLower(strings.TrimSpace(strings.SplitN(k, ";", 2)[0]))
		if t == "application/json" || strings.HasSuffix(t, "+json") && kind != "json" || t == "*/*" && kind == "" {
			pick, kind = k, "json"
		} else if t == "application/x-www-form-urlencoded" && kind == "" {
			pick, kind = k, "form"
		}
	}
	if kind == "" {
		if !b.yes("required") {
			return ""
		}
		return "It needs a body of the kind " + clip(strings.Join(content.keys, ", "), 80) + ", which is not supported."
	}
	op.Command.Body = kind
	s, why := l.deref(content.obj(pick).get("schema"))
	if s == nil {
		if strings.Contains(why, "missing") {
			return "Its body is not described."
		}
		return why
	}
	fs, why := l.object(s, nil, b.yes("required"), 0, nil)
	if why != "" {
		return why
	}
	if kind == "form" && slices.ContainsFunc(fs, func(f action.Field) bool { return f.Type == "json" || len(f.Path) > 1 }) {
		return "Its form contains whole objects, which is not supported."
	}
	op.Command.Fields = append(op.Command.Fields, fs...)
	return ""
}

// flat merges the parts of an allOf into one list of properties.
func (l *loader) flat(s *obj, depth int, props *obj, req map[string]bool) bool {
	if depth > 12 || l.steps > maxSteps {
		return false
	}
	l.steps++
	if parts, _ := s.get("allOf").([]any); len(parts) > 0 {
		for _, p := range parts {
			if o, _ := l.deref(p); o == nil || !l.flat(o, depth+1, props, req) {
				return false
			}
		}
	}
	if p := s.obj("properties"); p != nil {
		for _, k := range p.keys {
			props.set(k, p.m[k])
		}
	}
	if r, _ := s.get("required").([]any); r != nil {
		for _, k := range r {
			if n, ok := k.(string); ok {
				req[n] = true
			}
		}
	}
	return s.get("oneOf") == nil && s.get("anyOf") == nil && s.get("not") == nil
}

// object turns the properties of a body into fields. Objects inside of it become
// fields of their own down to the third level, anything stranger a field for JSON.
func (l *loader) object(s *obj, path []string, need bool, depth int, open []*obj) ([]action.Field, string) {
	props, req := &obj{m: map[string]any{}}, map[string]bool{}
	if !l.flat(s, 0, props, req) || len(props.keys) == 0 || typeOf(s) == "array" {
		if len(path) == 0 {
			return nil, "Its body has several possible shapes, or none that is described, which is not supported."
		}
		return []action.Field{l.raw(s, path, need)}, ""
	}
	out := []action.Field{}
	for _, k := range props.keys {
		p, why := l.deref(props.m[k])
		if p == nil {
			if strings.Contains(why, "another file") || req[k] && need {
				return nil, why
			}
			continue
		}
		if p.yes("readOnly") {
			continue
		}
		at := append(slices.Clone(path), k)
		must := need && req[k]
		isObj := typeOf(p) == "object" || p.obj("properties") != nil || p.get("allOf") != nil && !l.scalar(p)
		if isObj && depth < 2 && !slices.Contains(open, p) {
			fs, why := l.object(p, at, must, depth+1, append(open, p))
			if why != "" {
				return nil, why
			}
			out = append(out, fs...)
		} else {
			out = append(out, l.field(p, at, must))
		}
		if len(out) > action.MaxFields*2 {
			return nil, "It has more than 60 values."
		}
	}
	return out, ""
}

func (l *loader) scalar(s *obj) bool {
	parts, _ := s.get("allOf").([]any)
	for _, x := range parts {
		if o, _ := l.deref(x); o != nil && slices.Contains([]string{"string", "number", "integer", "boolean"}, typeOf(o)) {
			return true
		}
	}
	return false
}

func (l *loader) raw(s *obj, path []string, need bool) action.Field {
	return action.Field{Name: action.Name(strings.Join(path, "_")), Label: action.Label(strings.Join(path, " ")), Help: clean(s.str("description"), 200), In: "body", Wire: path[len(path)-1], Path: path, Type: "json", Required: need}
}

func typeOf(s *obj) string {
	switch t := s.get("type").(type) {
	case string:
		return t
	case []any: // version 3.1: ["string", "null"]
		for _, x := range t {
			if n, ok := x.(string); ok && n != "null" {
				return n
			}
		}
	}
	return ""
}

func (l *loader) field(s *obj, path []string, need bool) action.Field {
	f := l.raw(s, path, need)
	if parts, _ := s.get("allOf").([]any); len(parts) == 1 && typeOf(s) == "" { // a wrapper around one reference
		if o, _ := l.deref(parts[0]); o != nil {
			help := f.Help
			f = l.simple(o, f)
			if help != "" {
				f.Help = help
			}
			return f
		}
	}
	return l.simple(s, f)
}

func (l *loader) simple(s *obj, f action.Field) action.Field {
	if f.Help == "" {
		f.Help = clean(s.str("description"), 200)
	}
	enum, _ := s.get("enum").([]any)
	if c := s.get("const"); c != nil {
		enum = []any{c}
	}
	if d, ok := action.Scalar(s.get("default")); ok && len(d) <= 200 {
		f.Default = d
	}
	kind := typeOf(s)
	switch kind {
	case "string", "":
		if kind == "" && len(enum) == 0 {
			f.Default = ""
			return f // no kind given: JSON
		}
		f.Type = "text"
		switch s.str("format") {
		case "date":
			f.Type = "date"
		case "date-time":
			f.Type = "datetime"
		case "password":
			f.Hidden = true
		}
		if n, err := json.Number(s.str("maxLength")).Int64(); err == nil && n > 0 && n < 1e6 {
			f.MaxLen = int(n)
		}
		if p := s.str("pattern"); p != "" && len(p) <= 300 && f.Type == "text" && compiles(p) {
			f.Pattern = p
		}
	case "integer", "number":
		f.Type = kind
		for k, to := range map[string]*string{"minimum": &f.Min, "maximum": &f.Max} {
			if _, ok := action.Micros(s.str(k)); ok {
				*to = s.str(k)
			}
		}
	case "boolean":
		f.Type = "yes"
	case "array":
		it, _ := l.deref(s.get("items"))
		if t := typeOf(it); it != nil && t == "string" {
			f.Type = "list"
		}
		f.Default = ""
		return f
	default:
		f.Default = ""
		return f
	}
	if s.yes("writeOnly") || action.SecretKey(f.Wire) {
		f.Hidden = true
	}
	if len(enum) > 0 && len(enum) <= 300 && (kind == "string" || kind == "") {
		for _, e := range enum {
			if v, ok := action.Scalar(e); ok && len(v) <= 200 && v != "" {
				f.Choices = append(f.Choices, action.Choice{Value: v, Label: v})
			}
		}
		if len(f.Choices) > 0 {
			f.Type = "choice"
		}
	}
	return f
}

func compiles(p string) bool {
	c := action.Command{Method: "GET", Path: "/", Fields: []action.Field{{Name: "x", Wire: "x", In: "query", Type: "text", Pattern: p}}}
	return c.Check() == nil
}

func unique(fs []action.Field) {
	seen := map[string]bool{}
	for i := range fs {
		base := fs[i].Name
		if seen[base] {
			base = clipName(fs[i].In + "_" + base)
		}
		for n, w := 2, base; seen[base]; n++ {
			base = clipName(w) + itoa(n)
		}
		fs[i].Name = base
		seen[base] = true
	}
}

func clipName(s string) string {
	if len(s) > 36 {
		return s[:36]
	}
	return s
}
