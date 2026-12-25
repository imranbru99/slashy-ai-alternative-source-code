package app

import (
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/imranbru99/slashy-ai-alternative-source-code/internal/action"
	"github.com/imranbru99/slashy-ai-alternative-source-code/internal/platform"
)

const maxSteps = 8

// link is one step of a chain. Args are templates with places such as {client} or {1.id}.
type link struct {
	Line string            `json:"line"`
	Word string            `json:"word"`
	Args map[string]string `json:"args"`
}

var (
	holeRe = regexp.MustCompile(`\{([a-z0-9_.\-A-Z]+)\}`)
	backRe = regexp.MustCompile(`^([1-8])\.([A-Za-z0-9_\-.]{1,120})$`)
)

// readChain checks the steps that a manager wrote, one command line for each step.
func (s *service) readChain(ws int64, text string) ([]link, error) {
	out := []link{}
	for _, l := range strings.Split(strings.ReplaceAll(text, "\r", ""), "\n") {
		if l = strings.TrimSpace(l); l == "" {
			continue
		}
		n := len(out) + 1
		if n > maxSteps {
			return nil, fail("A chain can have up to %d steps.", maxSteps)
		}
		ln, err := action.ParseLine(l)
		if err != nil {
			return nil, fail("Step %d: %s", n, err)
		}
		cmd, _, err := s.command(ws, ln.Word)
		if err != nil {
			return nil, fail("Step %d: there is no command /%s.", n, ln.Word)
		}
		if ln.Dry {
			return nil, fail("Step %d: --dry belongs to a single command.", n)
		}
		args, err := ln.Values(shapeOf(cmd).Fields)
		if err != nil {
			return nil, fail("Step %d: %s", n, err)
		}
		for f, v := range args {
			for _, m := range holeRe.FindAllStringSubmatch(v, -1) {
				if b := backRe.FindStringSubmatch(m[1]); b != nil {
					if int(b[1][0]-'0') >= n {
						return nil, fail("Step %d: {%s} names a step that comes later.", n, m[1])
					}
				} else if !action.GoodName(m[1]) {
					return nil, fail("Step %d: {%s} is neither a value such as {client} nor a result such as {1.id}.", n, m[1])
				}
			}
			if strings.ContainsAny(holeRe.ReplaceAllString(v, ""), "{}") {
				return nil, fail("Step %d: a bracket in %s is not closed.", n, f)
			}
		}
		for _, f := range shapeOf(cmd).Fields {
			if f.Required && !f.Fixed && f.Default == "" && args[f.Name] == "" {
				return nil, fail("Step %d: /%s needs %s.", n, ln.Word, f.Name)
			}
			if f.Hidden && args[f.Name] != "" {
				return nil, fail("Step %d: %s is a hidden value. A chain would have to keep it, so it cannot be part of one.", n, f.Name)
			}
		}
		out = append(out, link{Line: l, Word: ln.Word, Args: args})
	}
	if len(out) == 0 {
		return nil, fail("Write at least one step.")
	}
	return out, nil
}

// asked lists the values that a person gives when the chain starts. Each takes its kind
// from the field where it is used on its own.
func (s *service) asked(ws int64, steps []link) []action.Field {
	out := []action.Field{}
	for _, l := range steps {
		cmd, _, _ := s.command(ws, l.Word)
		fields := shapeOf(cmd).Fields
		for _, f := range fields {
			v := l.Args[f.Name]
			for _, m := range holeRe.FindAllStringSubmatch(v, -1) {
				if backRe.MatchString(m[1]) || !action.GoodName(m[1]) {
					continue
				}
				i := slices.IndexFunc(out, func(x action.Field) bool { return x.Name == m[1] })
				if i < 0 {
					n := action.Field{Name: m[1], Label: action.Label(m[1]), In: "body", Wire: m[1], Type: "text"}
					if v == m[0] {
						n = f
						n.Name, n.Label, n.Fixed = m[1], action.Label(m[1]), false
					}
					n.Required = f.Required && f.Default == ""
					out = append(out, n)
				} else if f.Required && f.Default == "" {
					out[i].Required = true
				}
			}
		}
	}
	return out
}

// startChain checks what was given and begins the first step.
func (s *service) startChain(p person, ch Row, given map[string]string) (int64, error) {
	if ch.S("status") != "on" {
		return 0, fail("The chain /%s is switched off.", ch.S("word"))
	}
	steps := fromJSON[[]link](ch.S("steps"))
	for i, l := range steps { // nobody starts something that they may not finish
		cmd, conn, err := s.command(p.ws.I("id"), l.Word)
		if err != nil {
			return 0, fail("Step %d uses /%s, which does not exist any more.", i+1, l.Word)
		}
		if err := usable(p, cmd, conn); err != nil {
			return 0, err
		}
	}
	fields := s.asked(p.ws.I("id"), steps)
	given, _, err := s.resolve(p, action.Command{Fields: fields}, given)
	if err != nil {
		return 0, err
	}
	values, bad := action.Fill(fields, given, time.Now().In(p.zone))
	if len(bad) > 0 {
		return 0, wrong(bad)
	}
	id, err := s.a.DB.Insert("chainruns", Row{"workspace_id": p.ws.I("id"), "chain_id": ch.I("id"), "word": ch.S("word"), "title": ch.S("title"), "steps": toJSON(steps), "input": s.a.Seal(toJSON(values)), "user_id": p.uid, "origin": p.origin, "origin_name": p.name, "status": "running", "created_at": platform.Now()})
	if err != nil {
		return 0, err
	}
	s.advance(id)
	return id, nil
}

// fillHoles puts values into the places of a template once. Brackets inside of a value stay as they are.
func fillHoles(tpl string, input map[string]string, answers map[int]any) (string, error) {
	var bad error
	out := holeRe.ReplaceAllStringFunc(tpl, func(m string) string {
		name := m[1 : len(m)-1]
		b := backRe.FindStringSubmatch(name)
		if b == nil {
			return input[name]
		}
		v, ok := action.Pick(answers[int(b[1][0]-'0')], b[2])
		t, plain := action.Scalar(v)
		if !ok || !plain || t == action.Covered {
			bad = fail("The answer of step %s has no single value “%s”.", b[1], b[2])
		}
		return t
	})
	return out, bad
}

// advance goes on with a chain until it has to wait, ends or stops. Only one goroutine does this
// for a run at any time, and a step can exist only once in the database.
func (s *service) advance(run int64) {
	if run == 0 {
		return
	}
	defer s.runs.lock(run)()
	r, err := s.a.DB.One("SELECT * FROM chainruns WHERE id=? AND status IN ('running','waiting')", run)
	if err != nil || r == nil {
		return
	}
	steps, input, answers := fromJSON[[]link](r.S("steps")), fromJSON[map[string]string](s.a.Open(r.S("input"))), map[int]any{}
	stop := func(status, note string) {
		_, _ = s.a.DB.Run("UPDATE chainruns SET status=?, note=?, ended_at=? WHERE id=? AND status IN ('running','waiting')", status, platform.Trunc(600, note), platform.Now(), run)
		if status == "stopped" {
			s.a.Notify(r.I("user_id"), "Stopped: "+r.S("title"), fmt.Sprintf("/app/chainruns/%d", run))
		}
	}
	for i, l := range steps {
		n := i + 1
		sl, err := s.a.DB.One("SELECT * FROM slips WHERE run_id=? AND step=?", run, n)
		if err != nil {
			slog.Error("chain", "run", run, "err", err)
			return
		}
		if sl == nil {
			if !s.going(run) { // somebody stopped it in the meantime
				return
			}
			p, ok := s.member(r.I("workspace_id"), r.I("user_id"), r.S("origin"), r.S("origin_name"))
			if !ok {
				stop("stopped", fmt.Sprintf("Before step %d: the person who started this is no longer a member.", n))
				return
			}
			args := map[string]string{}
			for k, t := range l.Args {
				if args[k], err = fillHoles(t, input, answers); err != nil {
					stop("stopped", fmt.Sprintf("Before step %d: %s", n, err))
					return
				}
			}
			cmd, conn, err := s.command(r.I("workspace_id"), l.Word)
			var id int64
			if err == nil {
				id, err = s.propose(p, cmd, conn, args, extra{run: run, step: n})
			}
			if err != nil {
				if errors.Is(err, platform.ErrNotFound) {
					err = fail("/%s does not exist any more.", l.Word)
				}
				var w wrong
				var u platform.UserError
				if !errors.As(err, &w) && !errors.As(err, &u) {
					slog.Error("chain step", "run", run, "err", err)
					err = fail("Something went wrong in this application.")
				}
				stop("stopped", fmt.Sprintf("Before step %d: %s", n, err))
				return
			}
			if sl, err = s.a.DB.One("SELECT * FROM slips WHERE id=?", id); err != nil || sl == nil {
				return
			}
			if !s.going(run) {
				go s.void("run_id=?", "The chain was stopped.", run)
				return
			}
		}
		switch sl.S("status") {
		case "done":
			v, _ := action.Decode([]byte(s.a.Open(sl.S("answer"))))
			answers[n] = v
		case "waiting", "second", "sending":
			_, _ = s.a.DB.Run("UPDATE chainruns SET status='waiting' WHERE id=? AND status='running'", run)
			return
		default:
			stop("stopped", fmt.Sprintf("Step %d did not finish: %s", n, sl.S("outcome")))
			return
		}
	}
	stop("done", "")
}

func (s *service) going(run int64) bool {
	return s.a.DB.Int("SELECT COUNT(*) FROM chainruns WHERE id=? AND status IN ('running','waiting')", run) > 0
}

func (s *service) chainRoutes() {
	a := s.a
	a.Member("GET /app/chains", "viewer", func(c *ctx) error {
		list, err := a.DB.All("SELECT * FROM chains WHERE workspace_id=? ORDER BY word", c.WSID())
		if err != nil {
			return err
		}
		for _, r := range list {
			r["Steps"] = fromJSON[[]link](r.S("steps"))
		}
		runs, err := a.DB.All("SELECT r.*, u.name AS user_name FROM chainruns r LEFT JOIN users u ON u.id=r.user_id WHERE r.workspace_id=? AND (r.user_id=? OR ?) ORDER BY r.id DESC LIMIT 25", c.WSID(), c.UID(), c.Can("manager"))
		if err != nil {
			return err
		}
		return c.Render("chains", Row{"Title": "Chains", "List": list, "Runs": runs})
	})
	form := func(c *ctx, r Row, why string) error {
		steps := []string{}
		for _, l := range fromJSON[[]link](r.S("steps")) {
			steps = append(steps, l.Line)
		}
		if r.S("text") == "" {
			r["text"] = strings.Join(steps, "\n")
		}
		cmds, err := a.DB.All("SELECT * FROM commands WHERE workspace_id=? ORDER BY word", c.WSID())
		if err != nil {
			return err
		}
		for _, x := range cmds {
			x["Fields"] = shapeOf(x).Fields
		}
		title := "Add a chain"
		if r.I("id") > 0 {
			title = "Change /" + r.S("word")
		}
		return c.Render("chain_edit", Row{"Title": title, "Rec": r, "Why": why, "Commands": cmds})
	}
	a.Member("GET /app/chains/add", "manager", func(c *ctx) error { return form(c, Row{}, "") })
	a.Member("GET /app/chains/{id}/edit", "manager", func(c *ctx) error {
		r, err := a.Record("chains", c.WSID(), c.ID("id"))
		if err != nil {
			return err
		}
		return form(c, r, "")
	})
	save := func(c *ctx) error {
		id := c.ID("id")
		r := Row{"id": id, "word": strings.TrimPrefix(strings.ToLower(c.F("word")), "/"), "title": platform.Trunc(100, c.F("title")), "help": platform.Trunc(500, c.F("help")), "text": platform.Trunc(6000, c.F("steps"))}
		if id > 0 {
			if _, err := a.Record("chains", c.WSID(), id); err != nil {
				return err
			}
		}
		if r.S("title") == "" {
			r["title"] = action.Label(r.S("word") + " ")
		}
		if err := s.freeWord(c.WSID(), r.S("word"), "chains", id); err != nil {
			return form(c, r, err.Error())
		}
		steps, err := s.readChain(c.WSID(), r.S("text"))
		if err != nil {
			return form(c, r, err.Error())
		}
		now := platform.Now()
		if id == 0 {
			if a.DB.Int("SELECT COUNT(*) FROM chains WHERE workspace_id=?", c.WSID()) >= 200 {
				return fail("A workspace can have up to 200 chains.")
			}
			id, err = a.DB.Insert("chains", Row{"workspace_id": c.WSID(), "word": r.S("word"), "title": r.S("title"), "help": r.S("help"), "steps": toJSON(steps), "created_by": c.UID(), "created_at": now, "updated_at": now})
		} else {
			_, err = a.DB.Run("UPDATE chains SET word=?,title=?,help=?,steps=?,status=?,updated_at=? WHERE id=? AND workspace_id=?", r.S("word"), r.S("title"), r.S("help"), toJSON(steps), onOff(c.F("on")), now, id, c.WSID())
		}
		if err != nil {
			return err
		}
		c.Audit("chain.save", "/"+r.S("word"))
		return c.Go("/app/chains", "The chain /"+r.S("word")+" is saved.")
	}
	a.Member("POST /app/chains", "manager", save)
	a.Member("POST /app/chains/{id}", "manager", save)
	a.Member("POST /app/chains/{id}/delete", "manager", func(c *ctx) error {
		r, err := a.Record("chains", c.WSID(), c.ID("id"))
		if err != nil {
			return err
		}
		if _, err := a.DB.Run("DELETE FROM chains WHERE id=? AND workspace_id=?", r.I("id"), c.WSID()); err != nil {
			return err
		}
		c.Audit("chain.delete", "/"+r.S("word"))
		return c.Go("/app/chains", "The chain is deleted. What it did stays in the log.")
	})
	a.Member("GET /app/chainruns/{id}", "viewer", func(c *ctx) error {
		r, err := s.chainRun(c)
		if err != nil {
			return err
		}
		slips, err := a.DB.All("SELECT "+slipCols+slipFrom+"WHERE s.run_id=? ORDER BY s.step", r.I("id"))
		if err != nil {
			return err
		}
		type step struct {
			N    int
			Line string
			Slip Row
		}
		steps := []step{}
		for i, l := range fromJSON[[]link](r.S("steps")) {
			x := step{N: i + 1, Line: l.Line}
			for _, sl := range slips {
				if sl.I("step") == int64(i+1) {
					x.Slip = sl
				}
			}
			steps = append(steps, x)
		}
		return c.Render("chainrun", Row{"Title": r.S("title"), "Rec": r, "Steps": steps, "Given": fromJSON[map[string]string](a.Open(r.S("input")))})
	})
	a.Member("POST /app/chainruns/{id}/stop", "editor", func(c *ctx) error {
		r, err := s.chainRun(c)
		if err != nil {
			return err
		}
		done := a.DB.Int("SELECT COUNT(*) FROM slips WHERE run_id=? AND status='done'", r.I("id"))
		n, err := a.DB.Changed("UPDATE chainruns SET status='stopped', note=?, ended_at=? WHERE id=? AND status IN ('running','waiting')", fmt.Sprintf("Stopped by %s. Finished steps: %d.", c.User.S("name"), done), platform.Now(), r.I("id"))
		if err != nil {
			return err
		}
		if n == 0 {
			return fail("This chain has already ended.")
		}
		s.void("run_id=?", "The chain was stopped.", r.I("id"))
		return c.Go(fmt.Sprintf("/app/chainruns/%d", r.I("id")), "The chain is stopped. Steps that were done stay done.")
	})
}

func (s *service) chainRun(c *ctx) (Row, error) {
	r, err := s.a.DB.One("SELECT r.*, u.name AS user_name FROM chainruns r LEFT JOIN users u ON u.id=r.user_id WHERE r.id=? AND r.workspace_id=? AND (r.user_id=? OR ?)", c.ID("id"), c.WSID(), c.UID(), c.Can("manager"))
	if err == nil && r == nil {
		err = platform.ErrNotFound
	}
	return r, err
}

func onOff(v string) string {
	if v == "" {
		return "off"
	}
	return "on"
}

// freeWord makes sure that a word names one thing only.
func (s *service) freeWord(ws int64, word, table string, id int64) error {
	if !action.GoodWord(word) {
		return fail("A word has 2 to 40 small letters, digits or hyphens and starts with a letter.")
	}
	for _, t := range []string{"commands", "chains"} {
		self := int64(0)
		if t == table {
			self = id
		}
		if s.a.DB.Int("SELECT COUNT(*) FROM "+t+" WHERE workspace_id=? AND word=? AND id<>?", ws, word, self) > 0 {
			return fail("/%s already exists. Choose another word.", word)
		}
	}
	return nil
}
