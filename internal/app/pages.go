package app

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/imranbru99/slashy-ai-alternative-source-code/internal/action"
	"github.com/imranbru99/slashy-ai-alternative-source-code/internal/platform"
)

var stages = []string{"waiting", "second", "sending", "done", "failed", "unknown", "declined", "expired", "void", "dry"}

func pretty(s string) string {
	var b bytes.Buffer
	if s != "" && json.Indent(&b, []byte(s), "", "  ") == nil {
		return b.String()
	}
	return s
}

func csvSafe(s string) string {
	if formulaStart(s) {
		return "'" + s
	}
	return s
}

func (s *service) slipRoutes() {
	a := s.a
	a.Member("GET /app/slips/{id}", "viewer", func(c *ctx) error {
		sl, err := s.slip(c.WSID(), c.UID(), c.Can("manager"), c.ID("id"))
		if err != nil {
			return err
		}
		cmd, conn, err := s.pair("workspace_id=? AND id=?", c.WSID(), sl.I("command_id"))
		if err != nil && !errors.Is(err, platform.ErrNotFound) {
			return err
		}
		input, names := fromJSON[map[string]string](a.Open(sl.S("input"))), fromJSON[map[string]string](a.Open(sl.S("names")))
		shown := fromJSON[action.Request](a.Open(sl.S("shown")))
		type value struct{ Label, Value, Name string }
		values, seen := []value{}, map[string]bool{}
		if cmd != nil {
			for _, f := range shapeOf(cmd).Fields {
				if v, ok := input[f.Name]; ok {
					values = append(values, value{f.Label, v, names[f.Name]})
					seen[f.Name] = true
				}
			}
		}
		for k, v := range input {
			if !seen[k] {
				values = append(values, value{action.Label(k), v, names[k]})
			}
		}
		data := Row{"Title": sl.S("title"), "Sl": sl, "Values": values, "Rq": shown, "Body": pretty(shown.Body), "Host": hostOnly(shown.URL), "Cmd": cmd, "Conn": Row{"name": conn.S("name"), "auth": conn.S("auth"), "auth_name": conn.S("auth_name"), "id": conn.I("id")}}
		if raw := a.Open(sl.S("answer")); raw != "" {
			v, err := action.Decode([]byte(raw))
			if err == nil {
				if t, ok := v.(string); ok {
					data["Plain"] = t
				} else {
					data["Raw"] = pretty(raw)
					if g, ok := action.Table(v, cmd.S("answer_rows"), fromJSON[[]action.Column](cmd.S("answer_cols"))); ok && sl.S("status") == "done" {
						data["Grid"] = g
					} else if g, ok := action.Table(v, "", nil); ok {
						data["Grid"] = g
					}
				}
			}
		}
		p, st := who(c, "person"), sl.S("status")
		mine := sl.I("user_id") == c.UID()
		if cmd != nil && p.can(needs(cmd)) && c.Can("editor") {
			data["CanYes"] = st == "waiting" || st == "second" && c.Can("manager") && sl.I("first_by") != c.UID()
			data["CanUndo"] = st == "done" && cmd.I("undo_id") > 0 && a.DB.Int("SELECT COUNT(*) FROM slips WHERE undo_of=? AND status IN ('waiting','second','sending','done','unknown')", sl.I("id")) == 0
			data["CanAgain"] = st == "unknown" && sl.S("idem") != "" && sl.S("request") != ""
		}
		data["CanNo"] = (st == "waiting" || st == "second") && (mine || c.Can("manager"))
		data["CanSettle"] = st == "unknown" && c.Can("editor")
		if st == "waiting" || st == "second" {
			data["Held"] = s.held(c.WSID(), conn.S("slug"))
			data["Others"] = a.DB.Int("SELECT COUNT(*) FROM members WHERE workspace_id=? AND role IN ('manager','owner') AND user_id<>?", c.WSID(), c.UID())
		}
		if u := a.DB.Int("SELECT id FROM slips WHERE undo_of=? ORDER BY id DESC LIMIT 1", sl.I("id")); u > 0 {
			data["UndoneBy"] = u
		}
		if sl.I("standing_id") > 0 {
			data["Standing"], _ = a.DB.One("SELECT t.*, u.name AS giver FROM standing t LEFT JOIN users u ON u.id=t.created_by WHERE t.id=?", sl.I("standing_id"))
		}
		return c.Render("slip", data)
	})
	to := func(c *ctx) string { return fmt.Sprintf("/app/slips/%d", c.ID("id")) }
	a.Member("POST /app/slips/{id}/yes", "editor", func(c *ctx) error {
		msg, err := s.yes(who(c, "person"), c.ID("id"), c.F("mark"))
		if err != nil {
			return err
		}
		return c.Go(to(c), msg)
	})
	a.Member("POST /app/slips/{id}/no", "viewer", func(c *ctx) error {
		if err := s.decline(who(c, "person"), c.ID("id"), c.F("note")); err != nil {
			return err
		}
		return c.Go(to(c), "Declined. Nothing was sent.")
	})
	a.Member("POST /app/slips/{id}/settle", "editor", func(c *ctx) error {
		if err := s.settle(who(c, "person"), c.ID("id"), c.F("arrived") == "yes"); err != nil {
			return err
		}
		return c.Go(to(c), "Noted.")
	})
	a.Member("POST /app/slips/{id}/again", "editor", func(c *ctx) error {
		if err := s.again(who(c, "person"), c.ID("id")); err != nil {
			return err
		}
		return c.Go(to(c), "Sent again with the same key.")
	})
	a.Member("POST /app/slips/{id}/undo", "editor", func(c *ctx) error {
		id, err := s.undo(who(c, "person"), c.ID("id"))
		if err != nil {
			return err
		}
		return c.Go(fmt.Sprintf("/app/slips/%d", id), "")
	})
	where := func(c *ctx) (string, []any, Row) {
		q, args, f := "s.workspace_id=? AND (s.user_id=? OR ?)", []any{c.WSID(), c.UID(), c.Can("manager")}, Row{}
		if x := c.F("stage"); slices.Contains(stages, x) {
			q, f["stage"] = q+" AND s.status=?", x
			args = append(args, x)
		}
		if x := c.F("word"); x != "" {
			q, f["word"] = q+" AND s.word=?", x
			args = append(args, strings.TrimPrefix(x, "/"))
		}
		if c.F("kind") == "change" {
			q, f["kind"] = q+" AND s.change=1", "change"
		}
		return q, args, f
	}
	a.Member("GET /app/log", "viewer", func(c *ctx) error {
		q, args, f := where(c)
		pg, _ := strconv.ParseInt(c.F("page"), 10, 64)
		pg = max(1, min(pg, 100000))
		list, err := a.DB.All("SELECT "+slipCols+slipFrom+"WHERE "+q+" ORDER BY s.id DESC LIMIT 41 OFFSET ?", append(args, (pg-1)*40)...)
		if err != nil {
			return err
		}
		more := len(list) > 40
		words, err := a.DB.All("SELECT DISTINCT word FROM slips WHERE workspace_id=? AND (user_id=? OR ?) ORDER BY word", c.WSID(), c.UID(), c.Can("manager"))
		if err != nil {
			return err
		}
		keep := a.DB.Int("SELECT keep_days FROM deskprefs WHERE workspace_id=?", c.WSID())
		if keep == 0 {
			keep = 90
		}
		return c.Render("log", Row{"Title": "Log", "List": list[:min(40, len(list))], "More": more, "Page": pg, "Next": pg + 1, "Prev": pg - 1, "Filter": f, "Stages": stages, "Words": words, "Keep": keep})
	})
	a.Member("GET /app/log/export.csv", "viewer", func(c *ctx) error {
		q, args, _ := where(c)
		list, err := a.DB.All("SELECT "+slipCols+slipFrom+"WHERE "+q+" ORDER BY s.id DESC LIMIT 20000", args...)
		if err != nil {
			return err
		}
		c.W.Header().Set("Content-Type", "text/csv; charset=utf-8")
		c.W.Header().Set("Content-Disposition", `attachment; filename="log.csv"`)
		w := csv.NewWriter(c.W)
		at := func(r Row, k string) string {
			if r.I(k) == 0 {
				return ""
			}
			return time.Unix(r.I(k), 0).UTC().Format(time.RFC3339)
		}
		_ = w.Write([]string{"number", "started_utc", "sent_utc", "command", "connection", "started_by", "through", "first_yes", "second_yes", "status", "answer_code", "milliseconds", "times_sent", "outcome"})
		for _, r := range list {
			_ = w.Write([]string{r.S("id"), at(r, "created_at"), at(r, "sent_at"), csvSafe(r.S("line")), csvSafe(r.S("place")), csvSafe(r.S("user_name")), r.S("origin"), csvSafe(r.S("first_name")), csvSafe(r.S("second_name")), r.S("status"), r.S("code"), r.S("millis"), r.S("tries"), csvSafe(r.S("outcome"))})
		}
		w.Flush()
		return w.Error()
	})
	a.Member("POST /app/log/keep", "manager", func(c *ctx) error {
		n, _ := strconv.ParseInt(c.F("days"), 10, 64)
		if n < 1 || n > 730 {
			return fail("Choose between 1 and 730 days.")
		}
		if _, err := a.DB.Run("INSERT INTO deskprefs(workspace_id,keep_days) VALUES(?,?) ON CONFLICT(workspace_id) DO UPDATE SET keep_days=excluded.keep_days", c.WSID(), n); err != nil {
			return err
		}
		c.Audit("log.keep", fmt.Sprintf("%d days", n))
		return c.Go("/app/log", "Values and answers are deleted after "+strconv.FormatInt(n, 10)+" days. Who, what and when stays.")
	})
}

// undo writes a new slip with the opposite operation. It needs a yes like any other change.
func (s *service) undo(p person, id int64) (int64, error) {
	sl, err := s.slip(p.ws.I("id"), p.uid, p.can("manager"), id)
	if err != nil {
		return 0, err
	}
	cmd, _, err := s.pair("workspace_id=? AND id=?", p.ws.I("id"), sl.I("command_id"))
	if err != nil {
		return 0, err
	}
	if sl.S("status") != "done" || cmd.I("undo_id") == 0 {
		return 0, fail("There is no opposite for this.")
	}
	back, conn, err := s.pair("workspace_id=? AND id=?", p.ws.I("id"), cmd.I("undo_id"))
	if err != nil {
		return 0, fail("The opposite command does not exist any more.")
	}
	input := fromJSON[map[string]string](s.a.Open(sl.S("input")))
	answer, _ := action.Decode([]byte(s.a.Open(sl.S("answer"))))
	given := map[string]string{}
	for k, from := range fromJSON[map[string]string](cmd.S("undo_map")) {
		if n, ok := strings.CutPrefix(from, "input."); ok {
			given[k] = input[n]
		} else if n, ok := strings.CutPrefix(from, "answer."); ok {
			v, _ := action.Pick(answer, n)
			given[k], _ = action.Scalar(v)
		}
		if given[k] == "" || given[k] == action.Covered {
			return 0, fail("The value for %s is no longer known, so this cannot be taken back here.", k)
		}
	}
	out, err := s.propose(p, back, conn, given, extra{undoOf: id})
	var w wrong
	if errors.As(err, &w) {
		return 0, fail("This cannot be taken back: %s", w)
	}
	return out, err
}

// formulaStart tells whether a spreadsheet could run the text as a formula, also after blanks or with full-width signs.
func formulaStart(s string) bool {
	t := strings.TrimLeft(s, " \t\r\n\u00a0\ufeff\u3000")
	return t != "" && strings.ContainsRune("=+-@＝＋－＠", []rune(t)[0]) || s != "" && strings.ContainsRune("\t\r", rune(s[0]))
}
