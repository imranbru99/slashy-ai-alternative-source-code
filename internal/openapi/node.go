// Package openapi reads descriptions of other systems (OpenAPI 3, JSON or YAML)
// and turns their operations into commands. A description is a file from a
// stranger: nothing in it is fetched, and depth, size and repetition have limits.
package openapi

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"go.yaml.in/yaml/v3"
)

// Limits for one file.
const (
	MaxBytes = 3 << 20
	maxDepth = 60
	maxNodes = 300000
	maxOps   = 600
)

// Problem explains why a file or an operation cannot be used.
type Problem string

func (p Problem) Error() string { return string(p) }

func problem(f string, a ...any) error { return Problem(fmt.Sprintf(f, a...)) }

// obj is a map that remembers the order of its keys.
type obj struct {
	keys []string
	m    map[string]any
}

func (o *obj) set(k string, v any) {
	if _, ok := o.m[k]; !ok {
		o.keys = append(o.keys, k)
	}
	o.m[k] = v
}

func (o *obj) get(k string) any {
	if o == nil {
		return nil
	}
	return o.m[k]
}

func (o *obj) obj(k string) *obj { x, _ := o.get(k).(*obj); return x }
func (o *obj) str(k string) string {
	switch x := o.get(k).(type) {
	case string:
		return x
	case json.Number:
		return x.String()
	}
	return ""
}
func (o *obj) yes(k string) bool { b, _ := o.get(k).(bool); return b }

type reader struct{ nodes int }

func (r *reader) count(depth int) error {
	if r.nodes++; r.nodes > maxNodes {
		return problem("The file unfolds to more than %d parts. It may repeat itself through aliases.", maxNodes)
	}
	if depth > maxDepth {
		return problem("The file is nested more than %d levels deep.", maxDepth)
	}
	return nil
}

func parse(b []byte) (*obj, error) {
	if len(b) > MaxBytes {
		return nil, problem("The file is larger than %d MB.", MaxBytes>>20)
	}
	b = bytes.TrimSpace(bytes.TrimPrefix(b, []byte("\ufeff")))
	if len(b) == 0 {
		return nil, problem("The file is empty.")
	}
	r := &reader{}
	var v any
	var err error
	if b[0] == '{' {
		d := json.NewDecoder(bytes.NewReader(b))
		d.UseNumber()
		if v, err = r.json(d, 0); err == nil {
			if _, end := d.Token(); end != io.EOF {
				err = problem("Something follows after the end of the JSON.")
			}
		}
	} else {
		v, err = r.yaml(b)
	}
	if err != nil {
		if p, ok := err.(Problem); ok {
			return nil, p
		}
		return nil, problem("The file is neither valid JSON nor valid YAML.")
	}
	o, ok := v.(*obj)
	if !ok {
		return nil, problem("This is not an OpenAPI file.")
	}
	return o, nil
}

func (r *reader) json(d *json.Decoder, depth int) (any, error) {
	if err := r.count(depth); err != nil {
		return nil, err
	}
	t, err := d.Token()
	if err != nil {
		return nil, err
	}
	switch t {
	case json.Delim('{'):
		o := &obj{m: map[string]any{}}
		for d.More() {
			k, err := d.Token()
			if err != nil {
				return nil, err
			}
			v, err := r.json(d, depth+1)
			if err != nil {
				return nil, err
			}
			s, ok := k.(string)
			if !ok {
				return nil, problem("A key is no text.")
			}
			o.set(s, v)
		}
		_, err := d.Token()
		return o, err
	case json.Delim('['):
		l := []any{}
		for d.More() {
			v, err := r.json(d, depth+1)
			if err != nil {
				return nil, err
			}
			l = append(l, v)
		}
		_, err := d.Token()
		return l, err
	}
	return t, nil
}

func (r *reader) yaml(b []byte) (v any, err error) {
	defer func() { // the reader of the library is not ours, so a panic in it must stay in here
		if recover() != nil {
			v, err = nil, problem("The YAML in this file cannot be read.")
		}
	}()
	// brackets nested without end cost the library a lot, long before our own count begins
	if bytes.Count(b, []byte("[[[[[[[[")) > 0 || bytes.Count(b, []byte("{{{{{{{{")) > 0 {
		return nil, problem("The file is nested more than %d levels deep.", maxDepth)
	}
	var n yaml.Node // reading into a node leaves aliases as they are
	if err := yaml.Unmarshal(b, &n); err != nil {
		return nil, problem("The YAML in this file has a mistake: %s", clip(strings.TrimPrefix(err.Error(), "yaml: "), 160))
	}
	return r.node(&n, 0, map[*yaml.Node]bool{})
}

func (r *reader) node(n *yaml.Node, depth int, open map[*yaml.Node]bool) (any, error) {
	if err := r.count(depth); err != nil {
		return nil, err
	}
	switch n.Kind {
	case yaml.DocumentNode:
		if len(n.Content) == 0 {
			return nil, problem("The file is empty.")
		}
		return r.node(n.Content[0], depth, open)
	case yaml.AliasNode:
		if n.Alias == nil || open[n.Alias] {
			return nil, problem("An alias in this file contains itself.")
		}
		return r.node(n.Alias, depth+1, open)
	case yaml.SequenceNode:
		open[n] = true
		defer delete(open, n)
		l := []any{}
		for _, c := range n.Content {
			v, err := r.node(c, depth+1, open)
			if err != nil {
				return nil, err
			}
			l = append(l, v)
		}
		return l, nil
	case yaml.MappingNode:
		open[n] = true
		defer delete(open, n)
		o := &obj{m: map[string]any{}}
		for i := 0; i+1 < len(n.Content); i += 2 {
			v, err := r.node(n.Content[i+1], depth+1, open)
			if err != nil {
				return nil, err
			}
			k := n.Content[i]
			if k.Kind == yaml.AliasNode && k.Alias != nil {
				k = k.Alias
			}
			if k.Kind != yaml.ScalarNode {
				return nil, problem("A key in line %d is no text.", k.Line)
			}
			if k.ShortTag() == "!!merge" {
				if m, ok := v.(*obj); ok {
					for _, x := range m.keys {
						if _, has := o.m[x]; !has {
							o.set(x, m.m[x])
						}
					}
				}
				continue
			}
			o.set(k.Value, v)
		}
		return o, nil
	}
	switch n.ShortTag() {
	case "!!null":
		return nil, nil
	case "!!bool":
		return strings.EqualFold(n.Value, "true"), nil
	case "!!int", "!!float":
		return json.Number(n.Value), nil
	}
	return n.Value, nil
}

func clip(s string, n int) string {
	r := []rune(s)
	if len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}
