// Package action holds the parts of a request that need no network and no
// database: fields, command lines, building a request, reading an answer.
package action

import (
	"encoding/json"
	"fmt"
	"math/big"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Problem is a mistake that the person can put right.
type Problem string

func (p Problem) Error() string { return string(p) }

func problem(f string, a ...any) error { return Problem(fmt.Sprintf(f, a...)) }

// Choice is one value of a field with the words that people know it by.
type Choice struct {
	Value string `json:"value"`
	Label string `json:"label"`
}

// Lookup names a reading command whose answer offers the choices of a field.
type Lookup struct {
	Word  string `json:"word,omitempty"`
	Value string `json:"value,omitempty"`
	Label string `json:"label,omitempty"`
}

// Field is one value of a command and the place where it goes in the request.
type Field struct {
	Name     string   `json:"name"`
	Label    string   `json:"label"`
	Help     string   `json:"help,omitempty"`
	In       string   `json:"in"`             // path, query, header, body
	Wire     string   `json:"wire"`           // name in the other system
	Path     []string `json:"path,omitempty"` // keys down to a value in the body
	Type     string   `json:"type"`           // text, number, integer, yes, date, datetime, choice, list, json
	Choices  []Choice `json:"choices,omitempty"`
	Required bool     `json:"required,omitempty"`
	Default  string   `json:"default,omitempty"`
	Min      string   `json:"min,omitempty"`
	Max      string   `json:"max,omitempty"`
	MaxLen   int      `json:"max_len,omitempty"`
	Pattern  string   `json:"pattern,omitempty"`
	Fixed    bool     `json:"fixed,omitempty"`  // always the default, nobody is asked
	Hidden   bool     `json:"hidden,omitempty"` // kept out of the log
	Joined   bool     `json:"joined,omitempty"` // a list goes out as one value with commas
	Lookup   Lookup   `json:"lookup"`
}

// Types lists the kinds of fields.
var Types = []string{"text", "number", "integer", "yes", "date", "datetime", "choice", "list", "json"}

// Command describes a request with places for values.
type Command struct {
	Method string  `json:"method"`
	Path   string  `json:"path"`
	Body   string  `json:"body"` // json, form or empty
	Fields []Field `json:"fields"`
	Idem   string  `json:"idem,omitempty"` // header for a key that names one sending
}

// Header is one line of a request.
type Header struct{ Name, Value string }

// Request is exactly what goes out, except for the sign-in that is added while sending.
type Request struct {
	Method  string   `json:"method"`
	URL     string   `json:"url"`
	Headers []Header `json:"headers"`
	Body    string   `json:"body"`
}

const (
	// Covered stands in for a value that must not be seen.
	Covered = "•••••"
	// MaxFields is the most values that one command can have.
	MaxFields = 60
	maxValue  = 20000
)

var (
	nameRe   = regexp.MustCompile(`^[a-z][a-z0-9_]{0,39}$`)
	wordRe   = regexp.MustCompile(`^[a-z][a-z0-9-]{1,39}$`)
	headerRe = regexp.MustCompile("^[A-Za-z0-9!#$%&'*+.^_`|~-]{1,80}$")
	numberRe = regexp.MustCompile(`^-?[0-9]{1,12}(\.[0-9]{1,6})?$`)
	slotRe   = regexp.MustCompile(`\{([^{}/]+)\}`)
	pathRe   = regexp.MustCompile(`^/[A-Za-z0-9\-._~!$&'()*+,;=:@%/{} ]*$`)
	methods  = []string{"GET", "POST", "PUT", "PATCH", "DELETE"}
	// headers that a value may never set: they belong to the connection or to the sign-in
	ownHeaders = []string{"host", "content-length", "content-type", "content-encoding", "transfer-encoding", "connection", "keep-alive", "te", "trailer", "upgrade", "expect", "authorization", "cookie", "accept-encoding", "forwarded", "via"}
)

// GoodWord reports whether s can name a command.
func GoodWord(s string) bool { return wordRe.MatchString(s) }

// GoodName reports whether s can name a field.
func GoodName(s string) bool { return nameRe.MatchString(s) }

// GoodHeader reports whether a value may be sent in the header s.
func GoodHeader(s string) bool {
	l := strings.ToLower(s)
	return headerRe.MatchString(s) && !slices.Contains(ownHeaders, l) && !strings.HasPrefix(l, "proxy-") && !strings.HasPrefix(l, "sec-") && !strings.HasPrefix(l, "x-forwarded-")
}

// Word turns any name into a command word.
func Word(s string) string {
	w := strings.ReplaceAll(Name(s), "_", "-")
	if len(w) < 2 {
		return "command"
	}
	return w
}

// Name turns any name into a field name: clientId becomes client_id.
func Name(s string) string {
	var b strings.Builder
	last := '_'
	for _, r := range s {
		switch {
		case r >= 'A' && r <= 'Z':
			if last >= 'a' && last <= 'z' || last >= '0' && last <= '9' {
				b.WriteByte('_')
			}
			b.WriteRune(r + 32)
		case r >= 'a' && r <= 'z' || r >= '0' && r <= '9':
			b.WriteRune(r)
		default:
			if last != '_' {
				b.WriteByte('_')
			}
			last = '_'
			continue
		}
		last = r
	}
	out := strings.Trim(b.String(), "_")
	if out == "" || out[0] >= '0' && out[0] <= '9' {
		out = "f_" + out
	}
	if len(out) > 40 {
		out = out[:40]
	}
	return strings.Trim(out, "_")
}

// Label turns a field name into words.
func Label(s string) string {
	s = strings.ReplaceAll(Name(s), "_", " ")
	return strings.ToUpper(s[:1]) + s[1:]
}

// Check refuses a command that could not be sent as it is described.
func (c Command) Check() error {
	if !slices.Contains(methods, c.Method) {
		return problem("Choose GET, POST, PUT, PATCH or DELETE.")
	}
	if len(c.Path) > 500 || !pathRe.MatchString(c.Path) {
		return problem("The path starts with / and has no ? or #. Values go in fields.")
	}
	if dotted(c.Path) {
		return problem("The path cannot contain . or .. as a step.")
	}
	if !slices.Contains([]string{"", "json", "form"}, c.Body) {
		return problem("A body is JSON, a form, or nothing.")
	}
	if len(c.Fields) > MaxFields {
		return problem("A command can have up to %d fields.", MaxFields)
	}
	if c.Idem != "" && !GoodHeader(c.Idem) {
		return problem("The header for the sending key has a name that cannot be used.")
	}
	names, slots, places := map[string]bool{}, map[string]bool{}, [][]string{}
	for _, m := range slotRe.FindAllStringSubmatch(c.Path, -1) {
		slots[m[1]] = false
	}
	if strings.ContainsAny(slotRe.ReplaceAllString(c.Path, ""), "{}") {
		return problem("The path has a bracket that is not closed.")
	}
	for _, f := range c.Fields {
		if !GoodName(f.Name) {
			return problem("“%s” cannot be a field name. Use small letters, digits and _.", clip(f.Name, 40))
		}
		if names[f.Name] {
			return problem("Two fields are called %s.", f.Name)
		}
		names[f.Name] = true
		if !slices.Contains(Types, f.Type) {
			return problem("The field %s has an unknown kind.", f.Name)
		}
		if f.Wire == "" && f.In != "body" || len(f.Wire) > 200 || strings.ContainsFunc(f.Wire, unicode.IsControl) {
			return problem("The field %s needs the name that the other system uses.", f.Name)
		}
		switch f.In {
		case "path":
			if _, ok := slots[f.Wire]; !ok {
				return problem("The path has no place {%s} for the field %s.", clip(f.Wire, 40), f.Name)
			}
			slots[f.Wire] = true
			if !f.Required && !f.Fixed {
				return problem("The field %s is part of the path, so it must be required.", f.Name)
			}
		case "header":
			if !GoodHeader(f.Wire) || strings.EqualFold(f.Wire, c.Idem) {
				return problem("The field %s cannot set the header %s.", f.Name, clip(f.Wire, 40))
			}
		case "query":
		case "body":
			if c.Body == "" || c.Method == "GET" {
				return problem("The field %s goes in the body, and this request has none.", f.Name)
			}
			p := f.keys()
			if len(p) > 6 || c.Body == "form" && len(p) > 1 {
				return problem("The field %s lies too deep in the body.", f.Name)
			}
			for _, o := range places {
				n := min(len(o), len(p))
				if slices.Equal(o[:n], p[:n]) {
					return problem("The field %s takes the same place in the body as another one.", f.Name)
				}
			}
			places = append(places, p)
		default:
			return problem("The field %s has no place in the request.", f.Name)
		}
		if f.Pattern != "" {
			if _, err := regexp.Compile(f.Pattern); err != nil || len(f.Pattern) > 300 {
				return problem("The pattern of the field %s cannot be read.", f.Name)
			}
		}
		if f.Type == "choice" && len(f.Choices) == 0 && f.Lookup.Word == "" {
			return problem("The field %s needs choices, or a command that looks them up.", f.Name)
		}
		if f.Fixed && f.Default == "" && (f.Required || f.In == "path") {
			return problem("The field %s is fixed, so it needs a value.", f.Name)
		}
	}
	for s, used := range slots {
		if !used {
			return problem("The path has a place {%s} and no field fills it.", clip(s, 40))
		}
	}
	return nil
}

func (f Field) keys() []string {
	if len(f.Path) > 0 {
		return f.Path
	}
	return []string{f.Wire}
}

func dotted(p string) bool {
	for _, s := range strings.FieldsFunc(p, func(r rune) bool { return r == '/' || r == '\\' }) {
		if u, err := url.PathUnescape(s); err == nil {
			s = u
		}
		if s == "." || s == ".." || strings.ContainsAny(s, `/\`) && dotted(s) {
			return true
		}
	}
	return false
}

// Fill puts defaults in, checks every value and returns them in the form that is sent.
// Mistakes are returned by field name.
func Fill(fields []Field, given map[string]string, now time.Time) (map[string]string, map[string]string) {
	out, bad := map[string]string{}, map[string]string{}
	for k := range given {
		if i := slices.IndexFunc(fields, func(f Field) bool { return f.Name == k }); i < 0 {
			bad[k] = "This command has no field with this name."
		} else if fields[i].Fixed && strings.TrimSpace(given[k]) != fields[i].Default {
			bad[k] = "This value is fixed and cannot be changed here."
		}
	}
	for _, f := range fields {
		v := given[f.Name]
		if f.Type != "text" {
			v = strings.TrimSpace(v)
		}
		if v == "" || f.Fixed {
			v = f.Default
		}
		if v == "" {
			if f.Required {
				bad[f.Name] = "Needed."
			}
			continue
		}
		n, err := f.clean(v, now)
		if err != nil {
			bad[f.Name] = err.Error()
			continue
		}
		out[f.Name] = n
	}
	return out, bad
}

func (f Field) clean(v string, now time.Time) (string, error) {
	if !utf8.ValidString(v) || strings.ContainsRune(v, 0) {
		return "", problem("This text has characters that cannot be sent.")
	}
	if len(v) > maxValue {
		return "", problem("This is too long.")
	}
	if f.In != "body" {
		if strings.ContainsFunc(v, unicode.IsControl) {
			return "", problem("Line breaks and control characters are not possible here.")
		}
		if f.In == "path" && dotted(v) {
			return "", problem("This value would change the address.")
		}
		if f.In == "header" && strings.ContainsFunc(v, func(r rune) bool { return r > 126 }) {
			return "", problem("Only plain letters, digits and signs are possible here.")
		}
	}
	switch f.Type {
	case "number", "integer":
		if !numberRe.MatchString(v) {
			return "", problem("Write a number such as 1200 or 49.50, without spaces or commas.")
		}
		if f.Type == "integer" && strings.Contains(v, ".") {
			return "", problem("Write a whole number.")
		}
		v = plainNumber(v)
		if f.Min != "" && Compare(v, f.Min) < 0 {
			return "", problem("The smallest value is %s.", f.Min)
		}
		if f.Max != "" && Compare(v, f.Max) > 0 {
			return "", problem("The largest value is %s.", f.Max)
		}
	case "yes":
		switch strings.ToLower(v) {
		case "yes", "true", "1", "on", "y":
			return "true", nil
		case "no", "false", "0", "off", "n":
			return "false", nil
		}
		return "", problem("Write yes or no.")
	case "date":
		d, ok := day(v, now)
		if !ok {
			return "", problem("Write a date such as 2027-03-31, today, tomorrow or +14d.")
		}
		return d, nil
	case "datetime":
		for _, l := range []string{time.RFC3339, "2006-01-02T15:04:05", "2006-01-02T15:04", "2006-01-02 15:04"} {
			if t, err := time.ParseInLocation(l, v, now.Location()); err == nil {
				return t.Format(time.RFC3339), nil
			}
		}
		return "", problem("Write a date and a time such as 2027-03-31 14:30.")
	case "choice":
		if f.Lookup.Word != "" {
			return v, nil // the choices come from the other system and were checked there
		}
		c, err := Match(f.Choices, v)
		return c.Value, err
	case "list":
		items := []string{}
		for _, s := range strings.FieldsFunc(v, func(r rune) bool { return r == ',' || r == '\n' }) {
			if s = strings.TrimSpace(s); s != "" {
				items = append(items, s)
			}
		}
		if len(items) == 0 || len(items) > 200 {
			return "", problem("Write between 1 and 200 values with commas between them.")
		}
		return strings.Join(items, ","), nil
	case "json":
		x, err := Decode([]byte(v))
		if err != nil {
			return "", problem("This is not valid JSON.")
		}
		b, _ := json.Marshal(x)
		return string(b), nil
	default:
		if f.MaxLen > 0 && utf8.RuneCountInString(v) > f.MaxLen {
			return "", problem("Up to %d characters are possible.", f.MaxLen)
		}
		if f.Pattern != "" {
			if re, err := regexp.Compile(f.Pattern); err == nil && !re.MatchString(v) {
				return "", problem("This does not have the form that the other system expects.")
			}
		}
	}
	return v, nil
}

func plainNumber(v string) string {
	neg := strings.HasPrefix(v, "-")
	v = strings.TrimPrefix(v, "-")
	whole, frac, has := strings.Cut(v, ".")
	whole = strings.TrimLeft(whole, "0")
	if whole == "" {
		whole = "0"
	}
	if has {
		whole += "." + frac
	}
	if neg && strings.Trim(whole, "0.") != "" {
		return "-" + whole
	}
	return whole
}

// Compare compares two decimal numbers without rounding. Text that is no number counts as 0.
func Compare(a, b string) int { return rat(a).Cmp(rat(b)) }

func rat(s string) *big.Rat {
	if numberRe.MatchString(s) {
		if r, ok := new(big.Rat).SetString(s); ok {
			return r
		}
	}
	return new(big.Rat)
}

// Micros returns a decimal number in millionths. ok is false for anything else.
func Micros(s string) (n int64, ok bool) {
	if !numberRe.MatchString(s) {
		return 0, false
	}
	whole, frac, _ := strings.Cut(strings.TrimPrefix(s, "-"), ".")
	for _, r := range whole + (frac + "000000")[:6] {
		n = n*10 + int64(r-'0')
	}
	if s[0] == '-' {
		n = -n
	}
	return n, true
}

func day(v string, now time.Time) (string, bool) {
	const l = "2006-01-02"
	switch strings.ToLower(v) {
	case "today":
		return now.Format(l), true
	case "tomorrow":
		return now.AddDate(0, 0, 1).Format(l), true
	case "yesterday":
		return now.AddDate(0, 0, -1).Format(l), true
	}
	if m := regexp.MustCompile(`^([+-])([0-9]{1,4})d$`).FindStringSubmatch(v); m != nil {
		var n int
		_, _ = fmt.Sscan(m[2], &n)
		if m[1] == "-" {
			n = -n
		}
		return now.AddDate(0, 0, n).Format(l), true
	}
	t, err := time.Parse(l, v)
	return v, err == nil && t.Year() > 0
}

// Match finds the choice that a person means: its value, its name, or a part of the name that fits only one.
func Match(cs []Choice, v string) (Choice, error) {
	v = strings.TrimSpace(v)
	for _, c := range cs {
		if c.Value == v {
			return c, nil
		}
	}
	for _, same := range []func(Choice) bool{
		func(c Choice) bool { return strings.EqualFold(c.Label, v) || strings.EqualFold(c.Value, v) },
		func(c Choice) bool {
			l := strings.ToLower(c.Label)
			return v != "" && (strings.HasPrefix(l, strings.ToLower(v)) || strings.Contains(l, " "+strings.ToLower(v)))
		},
		func(c Choice) bool { return v != "" && strings.Contains(strings.ToLower(c.Label), strings.ToLower(v)) },
	} {
		hits := []Choice{}
		for _, c := range cs {
			if same(c) {
				hits = append(hits, c)
			}
		}
		if len(hits) == 1 {
			return hits[0], nil
		}
		if len(hits) > 1 {
			names := []string{}
			for _, h := range hits[:min(4, len(hits))] {
				names = append(names, clip(h.Label, 60)+" ("+clip(h.Value, 40)+")")
			}
			return Choice{}, problem("“%s” fits %d choices: %s. Write more of the name, or the value in brackets.", clip(v, 60), len(hits), strings.Join(names, ", "))
		}
	}
	names := []string{}
	for _, c := range cs[:min(6, len(cs))] {
		names = append(names, clip(c.Label, 40))
	}
	if len(names) == 0 {
		return Choice{}, problem("There is nothing to choose from at the moment.")
	}
	return Choice{}, problem("“%s” is not one of the choices. For example: %s.", clip(v, 60), strings.Join(names, ", "))
}

func clip(s string, n int) string {
	r := []rune(s)
	if len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

// Base checks the address of another system and returns it without a slash at the end.
func Base(s string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimRight(strings.TrimSpace(s), "/"))
	if err != nil || u.Scheme != "https" && u.Scheme != "http" || u.Hostname() == "" || len(s) > 500 {
		return nil, problem("Write an address that starts with https:// or http://.")
	}
	if u.User != nil {
		return nil, problem("The address cannot contain a user name or a password. Use the fields for signing in.")
	}
	if u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.Contains(s, "#") {
		return nil, problem("The address cannot contain ? or #.")
	}
	if dotted(u.EscapedPath()) || strings.ContainsFunc(s, func(r rune) bool { return r <= ' ' || r == '\\' }) {
		return nil, problem("The address has a part that cannot be used.")
	}
	return u, nil
}

// Host names the place that secrets are bound to: scheme, host and port.
func Host(s string) string {
	u, err := url.Parse(strings.TrimSpace(s))
	if err != nil {
		return ""
	}
	port := u.Port()
	if port == "" {
		port = map[string]string{"https": "443", "http": "80"}[u.Scheme]
	}
	return u.Scheme + "://" + strings.ToLower(u.Hostname()) + ":" + port
}

// Build makes the request. With covered set, hidden values are replaced and the result is only good for looking at.
func (c Command) Build(base string, values map[string]string, key string, covered bool) (Request, error) {
	u, err := Base(base)
	if err != nil {
		return Request{}, err
	}
	if err := c.Check(); err != nil {
		return Request{}, err
	}
	rq := Request{Method: c.Method, Headers: []Header{{"Accept", "application/json"}}}
	in, query, form, body := map[string]string{}, []string{}, []string{}, &tree{}
	for _, f := range c.Fields {
		v, ok := values[f.Name]
		if !ok {
			continue
		}
		hide := covered && f.Hidden
		if hide {
			v = Covered
		}
		vals := []string{v}
		if f.Type == "list" && !f.Joined && !hide {
			vals = strings.Split(v, ",")
		}
		switch f.In {
		case "path":
			if !hide {
				v = url.PathEscape(v)
			}
			in[f.Wire] = v
		case "query", "body":
			if f.In == "body" && c.Body == "json" {
				body.put(f.keys(), f.wire(v, hide))
				continue
			}
			name := f.Wire
			if f.In == "body" {
				name = f.keys()[0]
			}
			for _, x := range vals {
				if !hide {
					x = url.QueryEscape(x)
				}
				p := url.QueryEscape(name) + "=" + x
				if f.In == "query" {
					query = append(query, p)
				} else {
					form = append(form, p)
				}
			}
		case "header":
			rq.Headers = append(rq.Headers, Header{f.Wire, v})
		}
	}
	missing := ""
	path := slotRe.ReplaceAllStringFunc(c.Path, func(m string) string {
		v, ok := in[m[1:len(m)-1]]
		if !ok || v == "" {
			missing = m
		}
		return v
	})
	if missing != "" {
		return Request{}, problem("The path needs a value for %s.", clip(missing, 60))
	}
	root := u.Scheme + "://" + u.Host + strings.TrimRight(u.EscapedPath(), "/")
	rq.URL = root + strings.ReplaceAll(path, " ", "%20")
	if len(query) > 0 {
		rq.URL += "?" + strings.Join(query, "&")
	}
	switch {
	case c.Body == "json" && (len(body.keys) > 0 || c.Method != "GET" && c.Method != "DELETE"):
		b, err := json.Marshal(body)
		if err != nil {
			return Request{}, err
		}
		rq.Body = string(b)
		rq.Headers = append(rq.Headers, Header{"Content-Type", "application/json"})
	case c.Body == "form":
		rq.Body = strings.Join(form, "&")
		rq.Headers = append(rq.Headers, Header{"Content-Type", "application/x-www-form-urlencoded"})
	}
	if c.Idem != "" && key != "" {
		rq.Headers = append(rq.Headers, Header{c.Idem, key})
	}
	if covered {
		return rq, nil
	}
	// whatever the values were, the request must stay inside of the address that a manager entered
	got, err := url.Parse(rq.URL)
	if err != nil || got.Host != u.Host || got.Scheme != u.Scheme || got.User != nil || got.Fragment != "" || !strings.HasPrefix(got.EscapedPath(), strings.TrimRight(u.EscapedPath(), "/")+"/") || dotted(got.EscapedPath()) {
		return Request{}, problem("With these values the request would leave the address of the connection.")
	}
	return rq, nil
}

// wire is the value as it stands in a JSON body.
func (f Field) wire(v string, hide bool) any {
	if hide {
		return v
	}
	switch f.Type {
	case "number", "integer":
		return json.Number(v)
	case "yes":
		return v == "true"
	case "list":
		if !f.Joined {
			return strings.Split(v, ",")
		}
	case "json":
		return json.RawMessage(v)
	}
	return v
}

// tree is a JSON object that keeps the order of its keys.
type tree struct {
	keys []string
	vals map[string]any
}

func (t *tree) put(path []string, v any) {
	if t.vals == nil {
		t.vals = map[string]any{}
	}
	k := path[0]
	old, seen := t.vals[k]
	if !seen {
		t.keys = append(t.keys, k)
	}
	if len(path) == 1 {
		t.vals[k] = v
		return
	}
	sub, ok := old.(*tree)
	if !ok {
		sub = &tree{}
		t.vals[k] = sub
	}
	sub.put(path[1:], v)
}

// MarshalJSON writes the object in the order in which it was filled.
func (t *tree) MarshalJSON() ([]byte, error) {
	b := []byte{'{'}
	for i, k := range t.keys {
		if i > 0 {
			b = append(b, ',')
		}
		n, err := json.Marshal(k)
		if err != nil {
			return nil, err
		}
		v, err := json.Marshal(t.vals[k])
		if err != nil {
			return nil, err
		}
		b = append(append(append(b, n...), ':'), v...)
	}
	return append(b, '}'), nil
}
