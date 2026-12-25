package action

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

const (
	maxDepth = 60
	maxNodes = 200000
)

// Decode reads JSON of unknown origin: numbers stay as they were written, and depth and size have limits.
func Decode(b []byte) (any, error) {
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	n := 0
	v, err := decode(d, 0, &n)
	if err != nil {
		return nil, err
	}
	if _, err := d.Token(); err != io.EOF {
		return nil, errors.New("more than one value")
	}
	return v, nil
}

func decode(d *json.Decoder, depth int, n *int) (any, error) {
	if *n++; *n > maxNodes || depth > maxDepth {
		return nil, errors.New("too large or too deep")
	}
	t, err := d.Token()
	if err != nil {
		return nil, err
	}
	switch t {
	case json.Delim('['):
		out := []any{}
		for d.More() {
			v, err := decode(d, depth+1, n)
			if err != nil {
				return nil, err
			}
			out = append(out, v)
		}
		_, err := d.Token()
		return out, err
	case json.Delim('{'):
		out := map[string]any{}
		for d.More() {
			k, err := d.Token()
			if err != nil {
				return nil, err
			}
			v, err := decode(d, depth+1, n)
			if err != nil {
				return nil, err
			}
			s, ok := k.(string)
			if !ok {
				return nil, errors.New("a key is no text")
			}
			out[s] = v
		}
		_, err := d.Token()
		return out, err
	}
	return t, nil
}

// Pick follows a path such as items.0.id. An empty path is the whole answer.
func Pick(v any, path string) (any, bool) {
	if path == "" {
		return v, true
	}
	for _, k := range strings.Split(path, ".") {
		switch x := v.(type) {
		case map[string]any:
			n, ok := x[k]
			if !ok {
				return nil, false
			}
			v = n
		case []any:
			i, err := strconv.Atoi(k)
			if err != nil || i < 0 || i >= len(x) {
				return nil, false
			}
			v = x[i]
		default:
			return nil, false
		}
	}
	return v, true
}

// Text writes a value of an answer in one line.
func Text(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case json.Number:
		return x.String()
	case bool:
		if x {
			return "yes"
		}
		return "no"
	}
	b, _ := json.Marshal(v)
	return string(b)
}

// Scalar returns a value that can go into a field. Lists and objects cannot.
func Scalar(v any) (string, bool) {
	switch x := v.(type) {
	case string:
		return x, true
	case json.Number:
		return x.String(), true
	case bool:
		return strconv.FormatBool(x), true
	}
	return "", false
}

// Column is one shown field of an answer.
type Column struct {
	Path  string `json:"path"`
	Label string `json:"label"`
}

// Grid is an answer as a table, or as a card when it is one record.
type Grid struct {
	Columns []Column
	Rows    [][]string
	Card    bool
	Total   int
}

// Table turns an answer into rows. Without columns, it takes the first plain values it finds.
func Table(v any, rows string, cols []Column) (Grid, bool) {
	x, ok := Pick(v, rows)
	if !ok {
		return Grid{}, false
	}
	list, many := x.([]any)
	if !many {
		if m, isObj := x.(map[string]any); isObj {
			if rows == "" { // an envelope such as {"items": [...]}
				if k, only := envelope(m); only && (len(cols) == 0 || !record(m, m[k].([]any), cols)) {
					return Table(v, k, cols)
				}
			}
			list = []any{x}
		} else {
			return Grid{}, false
		}
	}
	if len(cols) == 0 {
		cols = guess(list)
	}
	g := Grid{Columns: cols, Card: !many, Total: len(list)}
	if len(cols) == 0 && len(list) > 0 {
		if _, isObj := list[0].(map[string]any); isObj {
			return Grid{}, false
		}
		g.Columns = []Column{{"", "Value"}}
	}
	for _, r := range list[:min(200, len(list))] {
		line := make([]string, len(g.Columns))
		for i, c := range g.Columns {
			if x, ok := Pick(r, c.Path); ok {
				line[i] = clip(Text(x), 300)
			}
		}
		g.Rows = append(g.Rows, line)
	}
	return g, true
}

// record reports whether the columns belong to the object itself and not to the list in it.
// One of them can be in both, such as the count of all and the count of one item.
func record(m any, list []any, cols []Column) bool {
	fits := func(v any) (n int) {
		for _, c := range cols {
			if _, ok := Pick(v, c.Path); ok {
				n++
			}
		}
		return n
	}
	if len(list) == 0 {
		return fits(m) == len(cols)
	}
	return fits(m) > fits(list[0])
}

func envelope(m map[string]any) (string, bool) {
	found := ""
	for k, v := range m {
		if l, ok := v.([]any); ok && !strings.Contains(k, ".") {
			if len(l) > 0 {
				if _, obj := l[0].(map[string]any); !obj {
					continue
				}
			}
			if found != "" {
				return "", false
			}
			found = k
		}
	}
	// a record that happens to contain a list has more plain values than an envelope
	return found, found != "" && len(m) <= 4 && m["id"] == nil
}

func guess(list []any) []Column {
	seen := map[string]bool{}
	for _, r := range list[:min(20, len(list))] {
		m, _ := r.(map[string]any)
		for k, v := range m {
			if _, ok := Scalar(v); ok && !strings.Contains(k, ".") {
				seen[k] = true
			}
		}
	}
	keys := make([]string, 0, len(seen))
	for k := range seen {
		keys = append(keys, k)
	}
	first := []string{"id", "number", "name", "title", "status", "state", "total", "amount"}
	slices.SortFunc(keys, func(a, b string) int {
		x, y := slices.Index(first, a), slices.Index(first, b)
		if x < 0 {
			x = 99
		}
		if y < 0 {
			y = 99
		}
		if x != y {
			return x - y
		}
		return strings.Compare(a, b)
	})
	out := []Column{}
	for _, k := range keys[:min(7, len(keys))] {
		out = append(out, Column{k, Label(k)})
	}
	return out
}

var secretWords = []string{"password", "passwd", "secret", "token", "apikey", "privatekey", "authorization", "credential", "accesskey", "clientkey"}

// SecretKey reports whether the name of a value suggests that nobody should read it.
func SecretKey(k string) bool {
	k = strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) {
			return unicode.ToLower(r)
		}
		return -1
	}, k)
	return slices.ContainsFunc(secretWords, func(w string) bool { return strings.Contains(k, w) })
}

// Cover replaces values in an answer that must not be kept or shown: those with
// telling names, and any place where one of the given secrets is repeated.
func Cover(v any, names, secrets []string) any {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, w := range x {
			_, plain := Scalar(w)
			if plain && (SecretKey(k) || slices.ContainsFunc(names, func(n string) bool { return strings.EqualFold(n, k) })) {
				out[CoverText(k, secrets)] = Covered
				continue
			}
			out[CoverText(k, secrets)] = Cover(w, names, secrets)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, w := range x {
			out[i] = Cover(w, names, secrets)
		}
		return out
	case string:
		return CoverText(x, secrets)
	case json.Number:
		if slices.Contains(secrets, x.String()) {
			return Covered
		}
	}
	return v
}

// CoverText replaces secrets inside of a text.
func CoverText(s string, secrets []string) string {
	for _, x := range secrets {
		if len(x) >= 4 {
			s = strings.ReplaceAll(s, x, Covered)
		}
	}
	return s
}

// Plain makes text of another system safe to show: no control characters, limited length.
func Plain(s string, n int) string {
	s = strings.ToValidUTF8(s, "�")
	s = strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return r
		}
		if unicode.IsControl(r) || r >= 0x202a && r <= 0x202e || r >= 0x2066 && r <= 0x2069 {
			return -1
		}
		return r
	}, s)
	return clip(s, n)
}
