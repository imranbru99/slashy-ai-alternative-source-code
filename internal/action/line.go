package action

import (
	"slices"
	"strings"
	"unicode"
)

// Line is a command as a person types it: /invoice client=Osei amount=120 note="two lamps" --dry
type Line struct {
	Word string
	Args map[string]string
	Bare []string // words without a field name
	Dry  bool
}

// token is one word of a line. Quoted text keeps its spaces.
type token struct {
	text string
	name string // the part before the first = outside of quotes
	has  bool
}

func tokens(s string) ([]token, error) {
	out, rs := []token{}, []rune(s)
	for i := 0; i < len(rs); {
		if unicode.IsSpace(rs[i]) {
			i++
			continue
		}
		var t token
		var b strings.Builder
		var quote rune
		for ; i < len(rs) && (quote != 0 || !unicode.IsSpace(rs[i])); i++ {
			r := rs[i]
			switch {
			case quote != 0 && r == '\\' && i+1 < len(rs) && (rs[i+1] == '\\' || closes(quote, rs[i+1])):
				i++
				b.WriteRune(rs[i])
			case quote != 0 && closes(quote, r):
				quote = 0
			case quote == 0 && (r == '"' || r == '“' || r == '„') && (b.Len() == 0):
				quote = r
			case quote == 0 && r == '=' && !t.has && b.Len() > 0:
				t.name, t.has = b.String(), true
				b.Reset()
			default:
				b.WriteRune(r)
			}
		}
		if quote != 0 {
			return nil, problem("A quotation mark is not closed.")
		}
		t.text = b.String()
		out = append(out, t)
	}
	return out, nil
}

func closes(open, r rune) bool {
	if open == '"' {
		return r == '"'
	}
	return r == '”' || r == '“' || r == '"'
}

// ParseLine reads a command line. It never fills placeholders: a value is only ever text.
func ParseLine(s string) (Line, error) {
	l := Line{Args: map[string]string{}}
	if len(s) > maxValue {
		return l, problem("This line is too long.")
	}
	ts, err := tokens(s)
	if err != nil {
		return l, err
	}
	if len(ts) == 0 {
		return l, problem("Write a command, for example /stock.")
	}
	l.Word = strings.ToLower(strings.TrimPrefix(ts[0].text, "/"))
	if ts[0].has || !GoodWord(l.Word) {
		return l, problem("A line starts with the word of a command, for example /stock.")
	}
	for _, t := range ts[1:] {
		switch {
		case t.has:
			n := strings.ToLower(t.name)
			if _, twice := l.Args[n]; twice {
				return l, problem("%s is given twice.", clip(n, 40))
			}
			l.Args[n] = t.text
		case t.text == "--dry":
			l.Dry = true
		default:
			l.Bare = append(l.Bare, t.text)
		}
	}
	return l, nil
}

// Values gives words without a name to the first field that a person is asked for and that has no value yet.
func (l Line) Values(fields []Field) (map[string]string, error) {
	out := map[string]string{}
	for k, v := range l.Args {
		if !slices.ContainsFunc(fields, func(f Field) bool { return f.Name == k }) {
			if n := nearest(fields, k); n != "" {
				return nil, problem("/%s has no field “%s”. Did you mean %s?", l.Word, clip(k, 40), n)
			}
			return nil, problem("/%s has no field “%s”.", l.Word, clip(k, 40))
		}
		out[k] = v
	}
	if len(l.Bare) == 0 {
		return out, nil
	}
	text := strings.Join(l.Bare, " ")
	for _, want := range []bool{true, false} {
		for _, f := range fields {
			if _, set := out[f.Name]; !set && !f.Fixed && f.Required == want {
				out[f.Name] = text
				return out, nil
			}
		}
	}
	return nil, problem("“%s” has no field name in front of it. Write name=value.", clip(text, 60))
}

func nearest(fields []Field, s string) string {
	best, at := "", 3
	for _, f := range fields {
		if f.Fixed {
			continue
		}
		if len(s) > 1 && strings.HasPrefix(f.Name, s) {
			return f.Name
		}
		if d := Distance(f.Name, clip(s, 40)); d < at {
			best, at = f.Name, d
		}
	}
	return best
}

// Distance counts the letters that differ between two words.
func Distance(a, b string) int {
	x, y := []rune(a), []rune(b)
	row := make([]int, len(y)+1)
	for j := range row {
		row[j] = j
	}
	for i := 1; i <= len(x); i++ {
		prev := row[0]
		row[0] = i
		for j := 1; j <= len(y); j++ {
			c := prev
			if x[i-1] != y[j-1] {
				c = min(prev, row[j], row[j-1]) + 1
			}
			prev, row[j] = row[j], c
		}
	}
	return row[len(y)]
}

// Write puts a command back in one line, so that it can be shown, kept and typed again.
func Write(word string, fields []Field, values map[string]string) string {
	b := "/" + word
	for _, f := range fields {
		v, ok := values[f.Name]
		if !ok || f.Fixed {
			continue
		}
		if f.Hidden {
			v = Covered
		}
		b += " " + f.Name + "=" + Quote(v)
	}
	return b
}

// Quote writes a value so that ParseLine reads the same value again.
func Quote(v string) string {
	if v != "" && !strings.ContainsFunc(v, func(r rune) bool { return unicode.IsSpace(r) || strings.ContainsRune("\"“„\\=", r) }) {
		return v
	}
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(v) + `"`
}
