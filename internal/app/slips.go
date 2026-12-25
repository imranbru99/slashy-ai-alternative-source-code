package app

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/imranbru99/slashy-ai-alternative-source-code/internal/action"
	"github.com/imranbru99/slashy-ai-alternative-source-code/internal/platform"
)

const slipDays = 7 // how long a request waits for a yes

// wrong carries mistakes in single fields back to the form.
type wrong map[string]string

func (w wrong) Error() string {
	out := []string{}
	for k, v := range w {
		out = append(out, k+": "+v)
	}
	slices.Sort(out)
	return strings.Join(out, " ")
}

type extra struct {
	dry    bool
	undoOf int64
	run    int64
	step   int
}

// command finds a command by its word, together with its connection.
func (s *service) command(ws int64, word string) (Row, Row, error) {
	return s.pair("workspace_id=? AND word=?", ws, word)
}

func (s *service) pair(where string, args ...any) (Row, Row, error) {
	cmd, err := s.a.DB.One("SELECT * FROM commands WHERE "+where, args...)
	if err != nil {
		return nil, nil, err
	}
	if cmd == nil {
		return nil, nil, platform.ErrNotFound
	}
	conn, err := s.a.DB.One("SELECT * FROM connections WHERE id=? AND workspace_id=?", cmd.I("connection_id"), cmd.I("workspace_id"))
	if err == nil && conn == nil {
		err = platform.ErrNotFound
	}
	return cmd, conn, err
}

// needs is the lowest role that may start a command. Nobody below an editor changes anything.
func needs(cmd Row) string {
	if cmd.B("change") && ranks[cmd.S("role")] < 2 {
		return "editor"
	}
	return cmd.S("role")
}

func usable(p person, cmd, conn Row) error {
	switch {
	case !p.can(needs(cmd)):
		return fail("Your role does not include /%s. It is open from the role %s upwards.", cmd.S("word"), needs(cmd))
	case cmd.S("status") != "on":
		return fail("/%s is switched off.", cmd.S("word"))
	case conn.S("status") != "active":
		return fail("The connection %s is paused.", conn.S("name"))
	}
	return nil
}

// held returns the notice that holds back changes to a connection.
func (s *service) held(ws int64, slug string) string {
	n, _ := s.a.DB.One("SELECT title FROM notices WHERE workspace_id=? AND hold=1 AND (connection='' OR connection=?) AND (until IS NULL OR until='' OR until>=?) ORDER BY id DESC LIMIT 1", ws, slug, time.Now().UTC().Format("2006-01-02"))
	return n.S("title")
}

// propose checks the values and writes a slip with the request exactly as it would be sent.
// Reading requests go out at once. Changes wait, unless a standing approval covers them.
func (s *service) propose(p person, cmd, conn Row, given map[string]string, x extra) (int64, error) {
	if err := usable(p, cmd, conn); err != nil {
		return 0, err
	}
	shape := shapeOf(cmd)
	given, names, err := s.resolve(p, shape, given)
	if err != nil {
		return 0, err
	}
	values, bad := action.Fill(shape.Fields, given, time.Now().In(p.zone))
	if len(bad) > 0 {
		return 0, wrong(bad)
	}
	key := ""
	if shape.Idem != "" {
		key = "cs-" + platform.Token(16)
	}
	rq, err := shape.Build(conn.S("base"), values, key, false)
	if err != nil {
		return 0, told(err)
	}
	seen, err := shape.Build(conn.S("base"), values, key, true)
	if err != nil {
		return 0, told(err)
	}
	hidden, keep := []string{}, map[string]string{}
	for _, f := range shape.Fields {
		if v, ok := values[f.Name]; ok {
			if f.Hidden {
				hidden = append(hidden, f.Name)
			} else {
				keep[f.Name] = v
			}
		}
	}
	now, change := platform.Now(), cmd.B("change")
	exact, shown := toJSON(rq), toJSON(seen)
	r := Row{"workspace_id": p.ws.I("id"), "command_id": cmd.I("id"), "connection_id": conn.I("id"), "cmd_rev": cmd.I("rev"), "conn_rev": conn.I("rev"), "word": cmd.S("word"), "title": cmd.S("title"), "place": conn.S("name"), "user_id": p.uid, "origin": p.origin, "origin_name": p.name,
		"status": "waiting", "change": cmd.I("change"), "risky": cmd.I("risky"), "line": platform.Trunc(600, action.Write(cmd.S("word"), shape.Fields, values)), "input": s.a.Seal(toJSON(keep)), "names": s.a.Seal(toJSON(names)), "request": s.a.Seal(exact), "shown": s.a.Seal(shown), "hidden": strings.Join(hidden, ", "),
		"mark": platform.Hash(fmt.Sprint(conn.I("id"), conn.I("rev"), cmd.I("id"), cmd.I("rev"), exact))[:32], "idem": key, "undo_of": x.undoOf, "run_id": x.run, "step": x.step, "created_at": now, "expires_at": now + slipDays*86400}
	switch {
	case x.dry:
		r["status"], r["request"], r["outcome"], r["ended_at"] = "dry", "", "This was a dry run. Nothing was sent.", now
	case !change:
		r["status"], r["sent_at"] = "sending", now
	}
	id, err := s.a.DB.Insert("slips", r)
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE") && x.undoOf > 0 {
			return 0, fail("Taking this back was already started.")
		}
		return 0, err
	}
	if x.dry {
		return id, nil
	}
	if !change {
		s.deliver(id)
		return id, nil
	}
	if cmd.B("risky") {
		return id, nil
	}
	if s.cover(id, p, cmd, conn, values) {
		s.deliver(id)
	}
	return id, nil
}

// cover looks for a standing approval and takes one use of it in the same step in which the slip starts.
func (s *service) cover(id int64, p person, cmd, conn Row, values map[string]string) bool {
	if s.held(p.ws.I("id"), conn.S("slug")) != "" {
		return false
	}
	list, err := s.a.DB.All("SELECT * FROM standing WHERE workspace_id=? AND command_id=? AND cmd_rev=? AND conn_rev=? AND status='active' AND until>? AND (user_id=0 OR user_id=?) ORDER BY id", p.ws.I("id"), cmd.I("id"), cmd.I("rev"), conn.I("rev"), platform.Now(), p.uid)
	if err != nil {
		return false
	}
	for _, a := range list {
		if p.origin != "person" && !a.B("auto") {
			continue
		}
		if f := a.S("only_field"); f != "" && values[f] != a.S("only_value") {
			continue
		}
		amount := int64(0)
		if a.I("amount_max") > 0 || a.I("sum_day") > 0 {
			n, ok := action.Micros(values[cmd.S("amount_field")])
			if !ok || n < 0 || a.I("amount_max") > 0 && n > a.I("amount_max") {
				continue
			}
			amount = n
		}
		if s.a.Spend(p.ws.I("id"), "sends", 1) != nil {
			return false
		}
		took := false
		err := s.do(func(q query) error {
			day := time.Now().UTC().Format("2006-01-02")
			u, err := one(q, "SELECT COUNT(*) n, COALESCE(SUM(amount),0) total FROM standing_uses WHERE standing_id=? AND day=?", a.I("id"), day)
			if err != nil {
				return err
			}
			if u.I("n") >= a.I("per_day") || a.I("sum_day") > 0 && (amount > a.I("sum_day") || u.I("total") > a.I("sum_day")-amount) {
				return nil
			}
			n, err := changed(q, "UPDATE slips SET status='sending', standing_id=?, sent_at=?, tries=1 WHERE id=? AND status='waiting' AND EXISTS(SELECT 1 FROM standing WHERE id=? AND status='active' AND until>?)"+first, a.I("id"), platform.Now(), id, a.I("id"), platform.Now())
			if err != nil || n == 0 {
				return err
			}
			took = true
			_, err = q.Exec("INSERT INTO standing_uses(workspace_id,standing_id,slip_id,day,amount,created_at) VALUES(?,?,?,?,?,?)", p.ws.I("id"), a.I("id"), id, day, amount, platform.Now())
			return err
		})
		if err == nil && took {
			return true
		}
		s.a.Meter(p.ws.I("id"), "sends", -1)
		if err != nil {
			slog.Error("standing approval", "err", err)
			return false
		}
	}
	return false
}

// intact is true while the connection and the command are the ones that the slip was written for.
const intact = " AND EXISTS(SELECT 1 FROM commands c JOIN connections n ON n.id=c.connection_id WHERE c.id=slips.command_id AND n.id=slips.connection_id AND c.workspace_id=slips.workspace_id AND c.rev=slips.cmd_rev AND n.rev=slips.conn_rev AND c.status='on' AND n.status='active')"

// first is the condition for sending the first time: a stopped chain sends nothing any more.
const first = intact + " AND (run_id=0 OR EXISTS(SELECT 1 FROM chainruns r WHERE r.id=slips.run_id AND r.status IN ('running','waiting')))"

const slipCols = "s.*, u.name AS user_name, f.name AS first_name, g.name AS second_name"
const slipFrom = " FROM slips s LEFT JOIN users u ON u.id=s.user_id LEFT JOIN users f ON f.id=s.first_by LEFT JOIN users g ON g.id=s.second_by "

// slip loads a slip that the person may see: their own ones, and all of them for a manager.
func (s *service) slip(ws, uid int64, manager bool, id int64) (Row, error) {
	r, err := s.a.DB.One("SELECT "+slipCols+slipFrom+"WHERE s.id=? AND s.workspace_id=? AND (s.user_id=? OR ?)", id, ws, uid, manager)
	if err == nil && r == nil {
		err = platform.ErrNotFound
	}
	return r, err
}

// yes is the decision of a person to send. mark is the fingerprint of what was on their screen.
func (s *service) yes(p person, id int64, mark string) (string, error) {
	sl, err := s.slip(p.ws.I("id"), p.uid, p.can("manager"), id)
	if err != nil {
		return "", err
	}
	if subtle.ConstantTimeCompare([]byte(mark), []byte(sl.S("mark"))) != 1 {
		return "", fail("The page did not show this request. Open it again and read it before you say yes.")
	}
	cmd, conn, err := s.pair("workspace_id=? AND id=?", p.ws.I("id"), sl.I("command_id"))
	if errors.Is(err, platform.ErrNotFound) {
		s.void("id=?", "The command was deleted.", id)
		return "", fail("The command does not exist any more. Nothing was sent.")
	}
	if err != nil {
		return "", err
	}
	if !p.can(needs(cmd)) || !p.can("editor") {
		return "", platform.ErrForbidden
	}
	if n := s.held(p.ws.I("id"), conn.S("slug")); n != "" {
		return "", fail("Changes are held back at the moment: %s", n)
	}
	now := platform.Now()
	from, set, args := "waiting", "first_by=?, first_at=?", []any{p.uid, now}
	switch sl.S("status") {
	case "waiting":
		if sl.B("risky") {
			n, err := s.a.DB.Changed("UPDATE slips SET status='second', first_by=?, first_at=? WHERE id=? AND status='waiting' AND expires_at>?"+first, p.uid, now, id, now)
			if err != nil {
				return "", err
			}
			if n == 0 {
				return "", s.why(id)
			}
			s.tell(p.ws.I("id"), p.uid, "Needs a second person: "+sl.S("title"), fmt.Sprintf("/app/slips/%d", id))
			return "Your yes is noted. A second person with the role manager or owner has to agree before anything is sent.", nil
		}
	case "second":
		if !p.can("manager") {
			return "", fail("The second yes needs a manager or an owner.")
		}
		if sl.I("first_by") == p.uid {
			return "", fail("You gave the first yes. The second one has to come from another person.")
		}
		from, set = "second", "second_by=?, second_at=?"
	default:
		return "", s.why(id)
	}
	args = append(args, now, id, from, now)
	n, err := s.a.DB.Changed("UPDATE slips SET status='sending', tries=1, "+set+", sent_at=? WHERE id=? AND status=? AND expires_at>?"+first, args...)
	if err != nil {
		return "", err
	}
	if n == 0 {
		return "", s.why(id)
	}
	if err := s.a.Spend(p.ws.I("id"), "sends", 1); err != nil {
		who := "first_by=0, first_at=NULL"
		if from == "second" {
			who = "second_by=0, second_at=NULL"
		}
		_, _ = s.a.DB.Run("UPDATE slips SET status=?, tries=0, sent_at=NULL, "+who+" WHERE id=? AND status='sending'", from, id)
		return "", err
	}
	s.deliver(id)
	s.advance(sl.I("run_id"))
	return "", nil
}

// why explains, from the present state of a slip, why a yes had no effect.
func (s *service) why(id int64) error {
	r, err := s.a.DB.One("SELECT * FROM slips WHERE id=?", id)
	if err != nil || r == nil {
		return platform.ErrNotFound
	}
	switch r.S("status") {
	case "sending", "done", "failed", "unknown":
		return fail("This request was already sent. It is not sent twice.")
	case "declined":
		return fail("This request was declined.")
	case "waiting", "second":
		if r.I("expires_at") <= platform.Now() {
			s.end(id, r.S("status"), "expired", "Nobody agreed within seven days. Nothing was sent.")
			return fail("This request is too old. Nothing was sent.")
		}
		if s.a.DB.Int("SELECT COUNT(*) FROM slips WHERE id=?"+intact, id) == 0 {
			s.void("id=?", "The command or the connection was changed after this request was written.", id)
			return fail("The command or the connection was changed after this request was written. Nothing was sent. Start it again to see the new request.")
		}
	}
	return fail("This request cannot be sent any more. Nothing was sent.")
}

// end closes a slip that was not sent and removes the request with its hidden values.
func (s *service) end(id int64, from, to, note string) bool {
	n, err := s.a.DB.Changed("UPDATE slips SET status=?, outcome=?, request='', ended_at=? WHERE id=? AND status=?", to, note, platform.Now(), id, from)
	if err == nil && n > 0 {
		r, _ := s.a.DB.One("SELECT run_id FROM slips WHERE id=?", id)
		s.advance(r.I("run_id"))
	}
	return err == nil && n > 0
}

// void ends waiting slips that no longer show what would be sent.
func (s *service) void(where, note string, args ...any) {
	list, _ := s.a.DB.All("SELECT id, status FROM slips WHERE status IN ('waiting','second') AND "+where, args...)
	for _, r := range list {
		s.end(r.I("id"), r.S("status"), "void", note+" Nothing was sent.")
	}
}

// decline is a no. The person who asked and every manager can say it.
func (s *service) decline(p person, id int64, note string) error {
	sl, err := s.slip(p.ws.I("id"), p.uid, p.can("manager"), id)
	if err != nil {
		return err
	}
	text := "Declined. Nothing was sent."
	if note = platform.Trunc(300, note); note != "" {
		text = "Declined: " + note
	}
	for _, from := range []string{"waiting", "second"} {
		if s.end(id, from, "declined", text) {
			if sl.I("user_id") != p.uid {
				s.a.Notify(sl.I("user_id"), "Declined: "+sl.S("title"), fmt.Sprintf("/app/slips/%d", id))
			}
			return nil
		}
	}
	return s.why(id)
}

// tell notifies managers and owners, except for the person who caused it.
func (s *service) tell(ws, not int64, title, href string) {
	list, _ := s.a.DB.All("SELECT user_id FROM members WHERE workspace_id=? AND role IN ('manager','owner') AND user_id<>?", ws, not)
	for _, m := range list {
		s.a.Notify(m.I("user_id"), title, href)
	}
}

// deliver sends a slip that is marked as being sent. It is called once for every time that mark is set.
// If the server stops in between, recover finds the mark and never sends again.
func (s *service) deliver(id int64) {
	sl, err := s.a.DB.One("SELECT * FROM slips WHERE id=? AND status='sending'", id)
	if err != nil || sl == nil {
		return
	}
	conn, err := s.a.DB.One("SELECT * FROM connections WHERE id=? AND workspace_id=? AND rev=? AND status='active'", sl.I("connection_id"), sl.I("workspace_id"), sl.I("conn_rev"))
	var out outcome
	if err != nil || conn == nil {
		out = outcome{state: "void", text: "The connection was changed in the last moment. Nothing was sent."}
	} else {
		s.gate <- struct{}{}
		c, cancel := context.WithTimeout(context.Background(), patience)
		out = s.send(c, conn, sl)
		cancel()
		<-s.gate
	}
	if sl.B("change") { // the lists of choices may be different now
		s.looks.drop(fmt.Sprintf("[%d,", sl.I("connection_id")))
	}
	cmd, _ := s.a.DB.One("SELECT * FROM commands WHERE id=?", sl.I("command_id"))
	secrets := s.secretsOf(conn)
	req := fromJSON[action.Request](s.a.Open(sl.S("request")))
	hide := []string{}
	if names := sl.S("hidden"); names != "" && cmd != nil {
		for _, f := range shapeOf(cmd).Fields {
			if f.Hidden {
				hide = append(hide, f.Wire)
			}
		}
		secrets = append(secrets, hiddenValues(shapeOf(cmd), req)...)
	}
	answer := ""
	if out.answer != nil {
		answer = toJSON(action.Cover(out.answer, hide, secrets))
	} else if out.plain != "" {
		answer = toJSON(action.CoverText(action.Plain(out.plain, 4000), secrets))
	}
	if len(answer) > 400<<10 {
		answer, out.text = "", strings.TrimSpace(out.text+" The answer was too long to keep.")
	}
	keep := "''"
	if out.state == "unknown" && sl.S("idem") != "" {
		keep = "request" // it may be sent again with the same key, if a person asks for it
	}
	_, err = s.a.DB.Run("UPDATE slips SET status=?, code=?, millis=?, outcome=?, answer=?, ended_at=?, request="+keep+" WHERE id=? AND status='sending'", out.state, out.code, out.millis, action.CoverText(out.text, secrets), s.a.Seal(answer), platform.Now(), id)
	if err != nil {
		slog.Error("noting an outcome", "slip", id, "err", err)
	}
	if out.state == "unknown" {
		s.a.Notify(sl.I("user_id"), "Please check: "+sl.S("title"), fmt.Sprintf("/app/slips/%d", id))
	}
}

// hiddenValues reads the hidden values out of the exact request, so that an echo of them can be covered.
func hiddenValues(c action.Command, rq action.Request) []string {
	out := []string{}
	body, _ := action.Decode([]byte(rq.Body))
	for _, f := range c.Fields {
		if !f.Hidden {
			continue
		}
		switch f.In {
		case "body":
			v := body
			for _, k := range append([]string{}, bodyKeys(f)...) {
				m, _ := v.(map[string]any)
				v = m[k]
			}
			if t, ok := action.Scalar(v); ok {
				out = append(out, t)
			}
		case "header":
			for _, h := range rq.Headers {
				if h.Name == f.Wire {
					out = append(out, h.Value)
				}
			}
		}
	}
	return out
}

func bodyKeys(f action.Field) []string {
	if len(f.Path) > 0 {
		return f.Path
	}
	return []string{f.Wire}
}

// settle records what a person found out about a request with an unknown outcome.
func (s *service) settle(p person, id int64, arrived bool) error {
	sl, err := s.slip(p.ws.I("id"), p.uid, p.can("manager"), id)
	if err != nil {
		return err
	}
	if !p.can("editor") {
		return platform.ErrForbidden
	}
	name := s.nameOf(p.uid)
	to, note := "failed", "Checked by "+name+": it did not arrive."
	if arrived {
		to, note = "done", "Checked by "+name+": it arrived."
	}
	n, err := s.a.DB.Changed("UPDATE slips SET status=?, outcome=?, request='' WHERE id=? AND status='unknown'", to, sl.S("outcome")+" "+note, id)
	if err == nil && n == 0 {
		return fail("This request does not wait for a check.")
	}
	return err
}

// again repeats a request with an unknown outcome under the same key, because a person asked for it.
func (s *service) again(p person, id int64) error {
	sl, err := s.slip(p.ws.I("id"), p.uid, p.can("manager"), id)
	if err != nil {
		return err
	}
	if !p.can("editor") {
		return platform.ErrForbidden
	}
	if sl.S("idem") == "" {
		return fail("The other system offers no key against sending twice, so this request is not repeated.")
	}
	if sl.I("sent_at") < platform.Now()-86400 {
		return fail("The first sending is more than a day old. Other systems forget their keys after some time, so check there instead.")
	}
	n, err := s.a.DB.Changed("UPDATE slips SET status='sending', tries=tries+1 WHERE id=? AND status='unknown' AND request<>'' AND tries<5"+intact, id)
	if err != nil {
		return err
	}
	if n == 0 {
		return fail("This request cannot be repeated. The command or the connection may have changed.")
	}
	s.deliver(id)
	return nil
}

// recover runs before the server takes requests. Whatever was being sent when it
// stopped has an unknown outcome, and nothing of it is sent again.
func (s *service) recover() error {
	if _, err := s.a.DB.Run("UPDATE slips SET status='unknown', ended_at=?, outcome='The server stopped while this was being sent. It may or may not have arrived. Please check in the other system.' WHERE status='sending' AND change=1", platform.Now()); err != nil {
		return err
	}
	if _, err := s.a.DB.Run("UPDATE slips SET status='failed', ended_at=?, request='', outcome='The server stopped while this was being read. Run it again.' WHERE status='sending' AND change=0", platform.Now()); err != nil {
		return err
	}
	runs, err := s.a.DB.All("SELECT id FROM chainruns WHERE status IN ('running','waiting')")
	for _, r := range runs {
		go s.advance(r.I("id"))
	}
	return err
}

// tidy ends old slips and deletes answers after the time that the workspace chose.
func (s *service) tidy(now time.Time) {
	old, _ := s.a.DB.All("SELECT id, status FROM slips WHERE status IN ('waiting','second') AND expires_at<=? LIMIT 500", now.Unix())
	for _, r := range old {
		s.end(r.I("id"), r.S("status"), "expired", "Nobody agreed within seven days. Nothing was sent.")
	}
	_, _ = s.a.DB.Run("UPDATE slips SET request='' WHERE request<>'' AND status='unknown' AND sent_at<?", now.Unix()-86400)
	_, _ = s.a.DB.Run("UPDATE slips SET answer='', input='', names='', shown='', line='/'||word WHERE shown<>'' AND status NOT IN ('waiting','second','sending') AND created_at < ? - 86400*COALESCE((SELECT keep_days FROM deskprefs d WHERE d.workspace_id=slips.workspace_id),90)", now.Unix())
	_, _ = s.a.DB.Run("UPDATE chainruns SET input='' WHERE input<>'' AND status IN ('done','stopped') AND created_at < ? - 86400*COALESCE((SELECT keep_days FROM deskprefs d WHERE d.workspace_id=chainruns.workspace_id),90)", now.Unix())
	_, _ = s.a.DB.Run("DELETE FROM hook_seen WHERE created_at<?", now.Unix()-8*86400)
}

func (s *service) nameOf(uid int64) string {
	r, _ := s.a.DB.One("SELECT name FROM users WHERE id=?", uid)
	return r.S("name")
}
