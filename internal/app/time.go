package app

import (
	"errors"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/imranbru99/slashy-ai-alternative-source-code/internal/action"
	"github.com/imranbru99/slashy-ai-alternative-source-code/internal/platform"
)

var rhythms = []string{"daily", "weekdays", "weekly", "monthly"}

// next finds the first moment after now. For weekly, day is 0 for Sunday to 6. For monthly it is
// the day of the month, and the last day of a shorter month stands in for it.
func next(now time.Time, every, clock string, day int, zone *time.Location) (time.Time, error) {
	at, err := time.Parse("15:04", clock)
	if err != nil {
		return time.Time{}, fail("Write a time such as 08:30.")
	}
	n := now.In(zone)
	for i := range 800 {
		d := time.Date(n.Year(), n.Month(), n.Day()+i, 12, 0, 0, 0, zone)
		fits := false
		switch every {
		case "daily":
			fits = true
		case "weekdays":
			fits = d.Weekday() != time.Saturday && d.Weekday() != time.Sunday
		case "weekly":
			fits = int(d.Weekday()) == day
		case "monthly":
			last := time.Date(d.Year(), d.Month()+1, 0, 12, 0, 0, 0, zone).Day()
			fits = d.Day() == min(day, last)
		}
		if t := time.Date(d.Year(), d.Month(), d.Day(), at.Hour(), at.Minute(), 0, 0, zone); fits && t.After(now) {
			return t, nil
		}
	}
	return time.Time{}, fail("Choose how often it happens.")
}

// fixedLine checks a line that is kept for later: a schedule or an incoming event.
func (s *service) fixedLine(p person, text string, holes bool) (string, target, error) {
	l, err := action.ParseLine(text)
	if err != nil {
		return "", target{}, told(err)
	}
	t, err := s.target(p.ws.I("id"), l.Word)
	if err != nil {
		return "", target{}, fail("There is no command /%s.", platform.Trunc(40, l.Word))
	}
	if t.cmd != nil && !p.can(needs(t.cmd)) {
		return "", target{}, platform.ErrForbidden
	}
	if l.Dry {
		return "", target{}, fail("Leave --dry out here.")
	}
	args, err := l.Values(t.fields)
	if err != nil {
		return "", target{}, told(err)
	}
	for _, f := range t.fields {
		if f.Hidden && args[f.Name] != "" {
			return "", target{}, fail("%s is a hidden value and cannot be kept here.", f.Name)
		}
		if f.Required && !f.Fixed && f.Default == "" && args[f.Name] == "" {
			return "", target{}, fail("/%s needs %s.", l.Word, f.Name)
		}
	}
	if !holes {
		check, _, err := s.resolve(p, action.Command{Fields: t.fields}, args)
		if err != nil {
			return "", target{}, fail("%s", err)
		}
		if _, bad := action.Fill(t.fields, check, time.Now().In(p.zone)); len(bad) > 0 {
			return "", target{}, fail("%s", wrong(bad))
		}
	}
	return l.Word, t, nil
}

// carry runs a kept line for its owner and returns what to note.
func (s *service) carry(p person, line string, fill func(string) (string, error)) (string, string, bool) {
	l, err := action.ParseLine(line)
	if err == nil {
		var t target
		if t, err = s.target(p.ws.I("id"), l.Word); err == nil {
			var args map[string]string
			if args, err = l.Values(t.fields); err == nil {
				for k, v := range args {
					if args[k], err = fill(v); err != nil {
						return err.Error(), "", false
					}
				}
				var to string
				if to, _, err = s.start(p, t, args, false); err == nil {
					return "Started.", to, true
				}
			}
		}
	}
	var w wrong
	var u platform.UserError
	var a action.Problem
	switch {
	case errors.Is(err, platform.ErrNotFound):
		return "/" + l.Word + " does not exist any more.", "", false
	case errors.As(err, &w), errors.As(err, &u), errors.As(err, &a):
		return platform.Trunc(400, err.Error()), "", false
	}
	slog.Error("kept line", "workspace", p.ws.I("id"), "err", err)
	return "Something went wrong in this application.", "", false
}

// clock starts what is due. A moment that was missed by more than an hour is noted and left out.
func (s *service) clock(now time.Time) {
	due, err := s.a.DB.All("SELECT * FROM schedules WHERE status='on' AND next_at<=? ORDER BY next_at LIMIT 200", now.Unix())
	if err != nil {
		slog.Error("schedules", "err", err)
		return
	}
	for _, r := range due {
		t, err := next(now, r.S("every"), r.S("clock"), int(r.I("day")), place(r.S("zone")))
		if err != nil {
			continue
		}
		// whoever moves the time on is the one that starts it
		if n, err := s.a.DB.Changed("UPDATE schedules SET next_at=?, last_at=? WHERE id=? AND next_at=? AND status='on'", t.Unix(), now.Unix(), r.I("id"), r.I("next_at")); err != nil || n == 0 {
			continue
		}
		go s.runSchedule(r, now)
	}
}

func (s *service) runSchedule(r Row, now time.Time) {
	defer func() {
		if v := recover(); v != nil {
			slog.Error("schedule", "id", r.I("id"), "value", v)
		}
	}()
	note := func(t string) {
		_, _ = s.a.DB.Run("UPDATE schedules SET note=? WHERE id=?", platform.Trunc(400, t), r.I("id"))
	}
	if now.Unix()-r.I("next_at") > 3600 {
		note("Left out, because the server was not running at the time.")
		s.a.Notify(r.I("user_id"), "A schedule was left out: "+platform.Trunc(60, r.S("line")), "/app/schedules")
		return
	}
	p, ok := s.member(r.I("workspace_id"), r.I("user_id"), "schedule", platform.Trunc(60, r.S("line")))
	if !ok || !p.can("editor") {
		_, _ = s.a.DB.Run("UPDATE schedules SET status='off', note='Switched off: the person who made it left or lost the role.' WHERE id=?", r.I("id"))
		s.tell(r.I("workspace_id"), 0, "A schedule was switched off: "+platform.Trunc(60, r.S("line")), "/app/schedules")
		return
	}
	p.zone = place(r.S("zone"))
	text, to, ok := s.carry(p, r.S("line"), func(v string) (string, error) { return v, nil })
	note(text)
	if !ok {
		s.a.Notify(p.uid, "A schedule did not work: "+platform.Trunc(60, r.S("line")), "/app/schedules")
		return
	}
	s.said(p, to)
}

// said tells the owner when something that started by itself now waits for a yes.
func (s *service) said(p person, to string) {
	kind, num, _ := strings.Cut(strings.TrimPrefix(to, "/app/"), "/")
	id, _ := strconv.ParseInt(num, 10, 64)
	table := map[string]string{"slips": "slips", "chainruns": "chainruns"}[kind]
	if table == "" {
		return
	}
	if r, _ := s.a.DB.One("SELECT status, title FROM "+table+" WHERE id=?", id); r.S("status") == "waiting" {
		s.a.Notify(p.uid, "Waits for your yes: "+r.S("title"), to)
	}
}

func (s *service) timeRoutes() {
	a := s.a
	page := func(c *ctx, rec Row, why string) error {
		list, err := a.DB.All("SELECT t.*, u.name AS person FROM schedules t JOIN users u ON u.id=t.user_id WHERE t.workspace_id=? AND (t.user_id=? OR ?) ORDER BY t.next_at", c.WSID(), c.UID(), c.Can("manager"))
		if err != nil {
			return err
		}
		for _, r := range list {
			r["when"] = time.Unix(r.I("next_at"), 0).In(place(r.S("zone"))).Format("Mon 2 Jan, 15:04")
		}
		return c.Render("schedules", Row{"Title": "Schedules", "List": list, "Rec": rec, "Why": why, "Rhythms": rhythms, "Days": []string{"Sunday", "Monday", "Tuesday", "Wednesday", "Thursday", "Friday", "Saturday"}})
	}
	a.Member("GET /app/schedules", "viewer", func(c *ctx) error {
		return page(c, Row{"every": "weekdays", "clock": "08:30", "zone": c.User.S("timezone")}, "")
	})
	a.Member("POST /app/schedules", "editor", func(c *ctx) error {
		rec := Row{"line": platform.Trunc(1000, c.F("line")), "every": c.F("every"), "clock": c.F("clock"), "zone": c.F("zone"), "weekday": c.F("weekday"), "monthday": c.F("monthday")}
		if a.DB.Int("SELECT COUNT(*) FROM schedules WHERE workspace_id=?", c.WSID()) >= 200 {
			return page(c, rec, "A workspace can have up to 200 schedules.")
		}
		if !slices.Contains(rhythms, rec.S("every")) {
			return page(c, rec, "Choose how often it happens.")
		}
		z, err := time.LoadLocation(rec.S("zone"))
		if err != nil || rec.S("zone") == "" || rec.S("zone") == "Local" {
			return page(c, rec, "Write a time zone such as Europe/Berlin.")
		}
		p := who(c, "person")
		p.zone = z
		if _, _, err := s.fixedLine(p, rec.S("line"), false); err != nil {
			if errors.Is(err, platform.ErrForbidden) {
				return err
			}
			return page(c, rec, err.Error())
		}
		day := 0
		if rec.S("every") == "weekly" {
			day, _ = strconv.Atoi(c.F("weekday"))
			day = min(max(day, 0), 6)
		} else {
			day, _ = strconv.Atoi(c.F("monthday"))
			day = min(max(day, 1), 31)
		}
		t, err := next(time.Now(), rec.S("every"), rec.S("clock"), day, z)
		if err != nil {
			return page(c, rec, err.Error())
		}
		if _, err := a.DB.Insert("schedules", Row{"workspace_id": c.WSID(), "user_id": c.UID(), "line": rec.S("line"), "every": rec.S("every"), "clock": rec.S("clock"), "day": day, "zone": rec.S("zone"), "next_at": t.Unix(), "created_at": platform.Now()}); err != nil {
			return err
		}
		c.Audit("schedule.add", platform.Trunc(80, rec.S("line")))
		return c.Go("/app/schedules", "Saved. The first time is "+t.Format("Monday, 2 January, 15:04")+".")
	})
	mine := func(c *ctx, table string) (Row, error) {
		r, err := a.Record(table, c.WSID(), c.ID("id"))
		if err == nil && r.I("user_id") != c.UID() && !c.Can("manager") {
			err = platform.ErrNotFound
		}
		return r, err
	}
	a.Member("POST /app/schedules/{id}/switch", "editor", func(c *ctx) error {
		r, err := mine(c, "schedules")
		if err != nil {
			return err
		}
		if r.S("status") == "on" {
			_, err = a.DB.Run("UPDATE schedules SET status='off' WHERE id=?", r.I("id"))
			return errors.Join(err, c.Go("/app/schedules", "The schedule is switched off."))
		}
		t, err := next(time.Now(), r.S("every"), r.S("clock"), int(r.I("day")), place(r.S("zone")))
		if err != nil {
			return err
		}
		_, err = a.DB.Run("UPDATE schedules SET status='on', note='', next_at=? WHERE id=?", t.Unix(), r.I("id"))
		return errors.Join(err, c.Go("/app/schedules", "The schedule is on."))
	})
	a.Member("POST /app/schedules/{id}/delete", "editor", func(c *ctx) error {
		r, err := mine(c, "schedules")
		if err != nil {
			return err
		}
		_, err = a.DB.Run("DELETE FROM schedules WHERE id=?", r.I("id"))
		return errors.Join(err, c.Go("/app/schedules", "The schedule is deleted."))
	})
}
