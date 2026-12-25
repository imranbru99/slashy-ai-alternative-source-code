package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"

	"github.com/imranbru99/slashy-ai-alternative-source-code/internal/action"
	"github.com/imranbru99/slashy-ai-alternative-source-code/internal/platform"
)

// publicSlip is a slip as the REST interface shows it.
func (s *service) publicSlip(r Row, whole bool) Row {
	out := Row{"id": r.I("id"), "command": r.S("word"), "line": r.S("line"), "connection": r.S("place"), "status": r.S("status"), "change": r.B("change"), "outcome": r.S("outcome"), "answer_code": r.I("code"), "milliseconds": r.I("millis"), "created_at": r.I("created_at"), "sent_at": r["sent_at"], "url": fmt.Sprintf("%s/app/slips/%d", s.a.Cfg.BaseURL, r.I("id"))}
	if whole {
		if rq := s.a.Open(r.S("shown")); rq != "" {
			out["request"] = json.RawMessage(rq)
		}
		if raw := s.a.Open(r.S("answer")); raw != "" {
			out["answer"] = json.RawMessage(raw)
		}
	}
	return out
}

func (s *service) apiRoutes() {
	a := s.a
	a.API("GET /api/v1/commands", "viewer", func(c *ctx) error {
		list, err := s.offered(c.WSID(), who(c, "api"))
		if err != nil {
			return err
		}
		out := []Row{}
		for _, r := range list {
			fields := []Row{}
			for _, f := range r["Fields"].([]action.Field) {
				if !f.Fixed {
					fields = append(fields, Row{"name": f.Name, "label": f.Label, "type": f.Type, "required": f.Required && f.Default == "", "choices": f.Choices, "looked_up": f.Lookup.Word != ""})
				}
			}
			out = append(out, Row{"command": r.S("word"), "title": r.S("title"), "connection": r.S("place"), "change": r.B("change"), "needs_two_people": r.B("risky"), "chain": r.B("chain"), "fields": fields})
		}
		return c.JSON(200, Row{"items": out})
	})
	a.API("POST /api/v1/commands/{word}", "viewer", func(c *ctx) error {
		b, err := io.ReadAll(io.LimitReader(c.R.Body, 256<<10))
		if err != nil {
			return fail("The body could not be read.")
		}
		values, dry := map[string]string{}, false
		if len(b) > 0 {
			v, err := action.Decode(b)
			m, ok := v.(map[string]any)
			if err != nil || !ok {
				return fail("The body has to be a JSON object such as {\"fields\": {\"client\": \"Osei\"}}.")
			}
			fields, ok := m["fields"].(map[string]any)
			if !ok && m["fields"] != nil {
				return fail("fields has to be an object.")
			}
			for k, x := range fields {
				t, plain := action.Scalar(x)
				if !plain && x != nil {
					t = action.Text(x) // for fields of the kind json
				}
				values[k] = t
			}
			dry, _ = m["dry"].(bool)
		}
		t, err := s.target(c.WSID(), c.R.PathValue("word"))
		if err != nil {
			return err
		}
		p := who(c, "api")
		if t.cmd != nil && !p.can(needs(t.cmd)) {
			return platform.ErrForbidden
		}
		_, id, err := s.start(p, t, values, dry)
		var w wrong
		if errors.As(err, &w) {
			return c.JSON(422, Row{"error": "some fields need attention", "fields": map[string]string(w)})
		}
		if err != nil {
			return err
		}
		if t.chain != nil {
			r, err := a.DB.One("SELECT * FROM chainruns WHERE id=?", id)
			if err != nil {
				return err
			}
			return c.JSON(202, Row{"chain_run": id, "status": r.S("status"), "note": r.S("note"), "url": fmt.Sprintf("%s/app/chainruns/%d", a.Cfg.BaseURL, id)})
		}
		r, err := a.DB.One("SELECT * FROM slips WHERE id=?", id)
		if err != nil {
			return err
		}
		code := 200
		if r.S("status") == "waiting" {
			code = 202
			s.said(p, fmt.Sprintf("/app/slips/%d", id))
		}
		return c.JSON(code, s.publicSlip(r, true))
	})
	a.API("GET /api/v1/slips", "viewer", func(c *ctx) error {
		pg, _ := strconv.ParseInt(c.R.URL.Query().Get("page"), 10, 64)
		pg = min(max(pg, 1), 100000)
		q, args := "s.workspace_id=? AND s.user_id=?", []any{c.WSID(), c.UID()}
		if x := c.R.URL.Query().Get("status"); x != "" {
			if !slices.Contains(stages, x) {
				return fail("There is no status “%s”.", platform.Trunc(40, x))
			}
			q, args = q+" AND s.status=?", append(args, x)
		}
		list, err := a.DB.All("SELECT "+slipCols+slipFrom+"WHERE "+q+" ORDER BY s.id DESC LIMIT 50 OFFSET ?", append(args, (pg-1)*50)...)
		if err != nil {
			return err
		}
		out := []Row{}
		for _, r := range list {
			out = append(out, s.publicSlip(r, false))
		}
		return c.JSON(200, Row{"items": out, "page": pg})
	})
	a.API("GET /api/v1/slips/{id}", "viewer", func(c *ctx) error {
		r, err := s.slip(c.WSID(), c.UID(), false, c.ID("id"))
		if err != nil {
			return err
		}
		return c.JSON(200, s.publicSlip(r, true))
	})
}
