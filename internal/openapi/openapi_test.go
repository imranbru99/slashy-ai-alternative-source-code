package openapi

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

const small = `
openapi: 3.0.3
info: {title: Shop}
servers: [{url: "https://{region}.shop.test/v2/", variables: {region: {default: eu}}}]
components:
  securitySchemes: {key: {type: apiKey, in: header, name: X-Key}}
  schemas:
    Money: {type: object, required: [amount], properties: {amount: {type: number, minimum: 0}, currency: {type: string, enum: [EUR, USD], default: EUR}}}
    Tree: {type: object, properties: {name: {type: string}, child: {$ref: '#/components/schemas/Tree'}}}
    Base: {type: object, required: [client], properties: {id: {type: string, readOnly: true}, client: {type: string}}}
    Invoice:
      allOf:
        - $ref: '#/components/schemas/Base'
        - {type: object, required: [total], properties: {total: {$ref: '#/components/schemas/Money'}, due: {type: string, format: date}, pin: {type: string, format: password}, extra: {oneOf: [{type: string}, {type: integer}]}}}
paths:
  /invoices/{id}:
    parameters: [{name: id, in: path, required: true, schema: {type: string}}]
    get: {operationId: getInvoice, summary: Show an invoice, tags: [Invoices]}
    delete: {operationId: deleteInvoice}
  /invoices:
    post:
      operationId: createInvoice
      parameters: [{name: Idempotency-Key, in: header, schema: {type: string}}, {name: Accept, in: header, schema: {type: string}}]
      requestBody: {required: true, content: {application/json: {schema: {$ref: '#/components/schemas/Invoice'}}}}
  /tree:
    post:
      requestBody: {content: {application/json: {schema: {$ref: '#/components/schemas/Tree'}}}}
  /away:
    get: {parameters: [{$ref: 'https://evil.test/x.yaml#/p'}]}
  /file:
    post: {requestBody: {required: true, content: {multipart/form-data: {schema: {type: object}}}}}
  /host:
    get: {parameters: [{name: Host, in: header, required: true, schema: {type: string}}]}
`

func op(t *testing.T, d *Doc, key string) Op {
	t.Helper()
	for _, o := range d.Ops {
		if o.Key == key {
			return o
		}
	}
	t.Fatal("no operation", key)
	return Op{}
}

func TestLoad(t *testing.T) {
	d, err := Load([]byte(small))
	if err != nil {
		t.Fatal(err)
	}
	if d.Base != "https://eu.shop.test/v2" || d.SignIn.Kind != "header" || d.SignIn.Header != "X-Key" || len(d.Ops) != 7 {
		t.Fatalf("%+v", d)
	}
	c := op(t, d, "POST /invoices")
	got := []string{}
	for _, f := range c.Command.Fields {
		got = append(got, f.Name+":"+f.Type+fmt.Sprint(f.Required))
	}
	if s := strings.Join(got, " "); c.Problem != "" || s != "client:texttrue total_amount:numbertrue total_currency:choicefalse due:datefalse pin:textfalse extra:jsonfalse" {
		t.Error(s, c.Problem)
	}
	if c.Command.Idem != "Idempotency-Key" || !c.Command.Fields[4].Hidden || c.Word != "create-invoice" {
		t.Errorf("%+v", c)
	}
	if tr := op(t, d, "POST /tree"); tr.Problem != "" || len(tr.Command.Fields) == 0 {
		t.Errorf("%+v", tr)
	}
	for _, k := range []string{"GET /away", "POST /file", "GET /host"} {
		if o := op(t, d, k); o.Problem == "" {
			t.Error(k, "has no problem")
		}
	}
	if !strings.Contains(op(t, d, "GET /away").Problem, "never opened") {
		t.Error("an external reference is not explained")
	}
}

func TestHostile(t *testing.T) {
	bomb := "openapi: 3.0.0\na: &a [x,x,x,x,x,x,x,x,x]\n"
	for c := 'b'; c <= 'l'; c++ {
		bomb += fmt.Sprintf("%c: &%c [*%c,*%c,*%c,*%c,*%c,*%c,*%c,*%c,*%c]\n", c, c, c-1, c-1, c-1, c-1, c-1, c-1, c-1, c-1, c-1)
	}
	wide := `{"openapi":"3.0.0","paths":{"/a":{"post":{"requestBody":{"content":{"application/json":{"schema":{"$ref":"#/components/schemas/S0"}}}}}}},"components":{"schemas":{`
	for i := range 40 { // every step refers to the next one many times
		if i > 0 {
			wide += ","
		}
		wide += fmt.Sprintf(`"S%d":{"allOf":[%s]}`, i, strings.TrimSuffix(strings.Repeat(fmt.Sprintf(`{"$ref":"#/components/schemas/S%d"},`, i+1), 30), ","))
	}
	wide += `}}}`
	many := `{"openapi":"3.0.0","paths":{`
	for i := range 3000 {
		many += fmt.Sprintf(`"/p%d":{"get":{}},`, i)
	}
	many = strings.TrimSuffix(many, ",") + "}}"
	files := map[string]string{
		"alias bomb": bomb, "own alias": "openapi: 3.0.0\npaths: &p {x: *p}\n", "empty": "", "text": "hello", "list": "[1]", "old": `{"swagger":"2.0"}`,
		"deep json": strings.Repeat(`{"a":`, 200000) + "1" + strings.Repeat("}", 200000), "deep yaml": "openapi: 3.0.0\nx: " + strings.Repeat("[ ", 400000), "deep yaml 2": "openapi: 3.0.0\nx: " + strings.Repeat("[", 400000),
		"deep blocks": "openapi: 3.0.0\n" + deepBlocks(2000), "large": strings.Repeat("a", MaxBytes+1), "no paths": "openapi: 3.0.0\npaths: {}", "bad": "a: b: c", "tab": "openapi:\t3.0\n\tx: 1",
		"tail": `{"openapi":"3.0.0"} {}`,
	}
	for name, f := range files {
		start := time.Now()
		if _, err := Load([]byte(f)); err == nil {
			t.Error(name, "was read")
		} else if _, ok := err.(Problem); !ok {
			t.Error(name, "gave an error that is not for people:", err)
		}
		if d := time.Since(start); d > 5*time.Second {
			t.Error(name, "took", d)
		}
	}
	start := time.Now()
	if d, err := Load([]byte(wide)); err == nil && d.Ops[0].Problem == "" {
		t.Error("a file that multiplies itself was offered")
	}
	if d, err := Load([]byte(many)); err != nil || len(d.Ops) != maxOps || d.Skipped != 3000-maxOps {
		t.Error("many operations", err)
	}
	loop := `{"openapi":"3.0.0","paths":{"/a":{"$ref":"#/paths/~1a"},"/b":{"get":{"parameters":[{"$ref":"#/components/parameters/P"}]}}},"components":{"parameters":{"P":{"$ref":"#/components/parameters/Q"},"Q":{"$ref":"#/components/parameters/P"}}}}`
	d, err := Load([]byte(loop))
	if err != nil {
		t.Fatal(err)
	}
	for _, o := range d.Ops {
		if o.Problem == "" {
			t.Error(o.Key, "refers to itself and is offered")
		}
	}
	if d := time.Since(start); d > 10*time.Second {
		t.Error("took", d)
	}
}

func deepBlocks(n int) string {
	var b strings.Builder
	for i := range n {
		b.WriteString(strings.Repeat(" ", i) + "a:\n")
	}
	return b.String()
}

func FuzzLoad(f *testing.F) {
	f.Add([]byte(small))
	f.Add([]byte(`{"openapi":"3.1.0","paths":{"/a":{"get":{"parameters":[{"name":"x","in":"query","schema":{"type":["string","null"]}}]}}}}`))
	f.Fuzz(func(t *testing.T, b []byte) {
		d, err := Load(b)
		if err != nil {
			return
		}
		for _, o := range d.Ops {
			if o.Problem == "" {
				if err := o.Command.Check(); err != nil {
					t.Fatal(o.Key, err)
				}
			}
		}
	})
}
