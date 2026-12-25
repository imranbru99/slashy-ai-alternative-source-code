package app

import (
	"fmt"
	"time"

	"github.com/imranbru99/slashy-ai-alternative-source-code/internal/action"
	"github.com/imranbru99/slashy-ai-alternative-source-code/internal/platform"
)

// Seed fills the demo workspace. Every slip in it went through the same code as a real one,
// against the practice system. Only the times are moved into the past afterwards.
func Seed(a *platform.App, ws, owner int64) error {
	s := newService(a)
	if err := s.starter(ws, owner); err != nil {
		return err
	}
	id := func(mail string) int64 { return a.DB.Int("SELECT id FROM users WHERE email=?", mail+"@demo.test") }
	elena, ok1 := s.member(ws, id("editor"), "person", "")
	mahin, ok2 := s.member(ws, id("manager"), "person", "")
	if !ok1 || !ok2 {
		return fmt.Errorf("demo people are missing")
	}
	now := platform.Now()
	cmd, conn, err := s.command(ws, "invoice")
	if err != nil {
		return err
	}
	if _, err := a.DB.Insert("standing", Row{"workspace_id": ws, "command_id": cmd.I("id"), "cmd_rev": cmd.I("rev"), "conn_rev": conn.I("rev"), "per_day": 5, "amount_max": 500e6, "sum_day": 1500e6, "until": time.Now().UTC().Truncate(24*time.Hour).AddDate(0, 2, 0).Unix(), "created_by": mahin.uid, "created_at": now - 6*86400}); err != nil {
		return err
	}
	var last int64
	run := func(p person, ago int64, line string) error {
		l, err := action.ParseLine(line)
		if err != nil {
			return err
		}
		t, err := s.target(ws, l.Word)
		if err != nil {
			return err
		}
		v, err := l.Values(t.fields)
		if err != nil {
			return err
		}
		_, last, err = s.start(p, t, v, l.Dry)
		if err != nil {
			return fmt.Errorf("%s: %w", line, err)
		}
		if t.chain != nil {
			_, err = a.DB.Run("UPDATE chainruns SET created_at=created_at-? WHERE id=?", ago, last)
			last = a.DB.Int("SELECT id FROM slips WHERE run_id=? ORDER BY step DESC LIMIT 1", last)
		}
		return err
	}
	mark := func(id int64) string {
		r, _ := a.DB.One("SELECT mark FROM slips WHERE id=?", id)
		return r.S("mark")
	}
	yes := func(p person) error {
		_, err := s.yes(p, last, mark(last))
		return err
	}
	back := func(ago int64) error { // everything that is not yet in the past
		_, err := a.DB.Run("UPDATE slips SET created_at=created_at-?1, sent_at=sent_at-?1, ended_at=ended_at-?1, first_at=first_at-?1, second_at=second_at-?1, expires_at=expires_at-?1 WHERE workspace_id=?2 AND created_at>=?3", ago, ws, now)
		return err
	}
	type act struct {
		by    person
		line  string
		yes   []person
		mood  string
		after func() error
		ago   int64
	}
	for _, x := range []act{
		{by: elena, line: "/stock below=20", ago: 29 * 3600},
		{by: elena, line: "/order client=Moreau item=Pico quantity=4 note=\"Gift wrap, please\"", yes: []person{elena}, ago: 28 * 3600},
		{by: elena, line: "/invoice client=Moreau amount=156 order=O-2042", ago: 27 * 3600},
		{by: mahin, line: "/order client=Hanazono item=Fold quantity=6", yes: []person{mahin}, ago: 26 * 3600, after: func() error {
			u, err := s.undo(mahin, last)
			if err != nil {
				return err
			}
			last = u
			return yes(mahin)
		}},
		{by: elena, line: "/order client=Baltazar item=Bell quantity=40", yes: []person{elena}, ago: 25 * 3600},
		{by: elena, line: "/invoice client=Hanazono amount=2100 memo=Showroom", ago: 24 * 3600, after: func() error { return s.decline(mahin, last, "They pay per lamp now, please write single invoices.") }},
		{by: mahin, line: "/count-stock item=P-01 count=452", yes: []person{mahin}, mood: "lose", ago: 5 * 3600},
		{by: elena, line: "/orders status=open", ago: 3 * 3600},
		{by: elena, line: "/refund invoice=INV-2037 amount=48 reason=late", yes: []person{elena}, ago: 2 * 3600},
		{by: elena, line: "/sell client=Lindqvist item=Heron quantity=4", yes: []person{elena}, ago: 50 * 60},
		{by: elena, line: "/invoice client=Baltazar amount=1240 due=+30d memo=\"Lobby, second part\"", ago: 9 * 60},
	} {
		if x.mood != "" {
			if _, err := a.DB.Run("UPDATE practice SET mood=? WHERE workspace_id=?", x.mood, ws); err != nil {
				return err
			}
		}
		if err := run(x.by, x.ago, x.line); err != nil {
			return err
		}
		for _, p := range x.yes {
			if err := yes(p); err != nil {
				return fmt.Errorf("%s: %w", x.line, err)
			}
		}
		if x.after != nil {
			if err := x.after(); err != nil {
				return err
			}
		}
		if err := back(x.ago); err != nil {
			return err
		}
	}
	// today's part of the standing approval was used yesterday
	if _, err := a.DB.Run("UPDATE standing_uses SET day=?, created_at=created_at-86400 WHERE workspace_id=?", time.Now().UTC().AddDate(0, 0, -1).Format("2006-01-02"), ws); err != nil {
		return err
	}
	next, err := next(time.Now(), "weekdays", "08:30", 1, time.UTC)
	if err != nil {
		return err
	}
	if _, err := a.DB.Insert("schedules", Row{"workspace_id": ws, "user_id": elena.uid, "line": "/stock below=20", "every": "weekdays", "clock": "08:30", "day": 1, "zone": "UTC", "next_at": next.Unix(), "created_at": now - 9*86400}); err != nil {
		return err
	}
	if _, err := a.DB.Insert("hooks", Row{"workspace_id": ws, "user_id": mahin.uid, "name": "Web shop", "token": platform.Token(16), "secret": a.Seal("whk_" + platform.Token(24)), "line": "/order client={event.order.client} item={event.order.item} quantity={event.order.pieces}", "created_at": now - 8*86400}); err != nil {
		return err
	}
	ship, err := a.DB.Insert("connections", Row{"workspace_id": ws, "name": "Parcel desk", "slug": "parcel-desk", "base": "https://parcels.example.com/v2", "auth": "header", "auth_name": "X-Api-Key", "status": "paused", "created_by": mahin.uid, "created_at": now - 4*86400, "updated_at": now - 4*86400})
	if err != nil {
		return err
	}
	for _, c := range []struct {
		word, title string
		shape       action.Command
	}{
		{"track", "Where is a parcel", action.Command{Method: "GET", Path: "/parcels/{number}", Fields: []action.Field{{Name: "number", Label: "Number", In: "path", Wire: "number", Type: "text", Required: true}}}},
		{"pickup", "Ask for a pickup", action.Command{Method: "POST", Path: "/pickups", Body: "json", Idem: "Idempotency-Key", Fields: []action.Field{{Name: "date", Label: "Day", In: "body", Wire: "date", Type: "date", Required: true, Default: "tomorrow"}, {Name: "parcels", Label: "Parcels", In: "body", Wire: "parcels", Type: "integer", Required: true, Min: "1", Max: "60"}}}},
	} {
		if _, err := a.DB.Insert("commands", Row{"workspace_id": ws, "connection_id": ship, "word": c.word, "title": c.title, "change": b2i(c.shape.Method != "GET"), "role": map[bool]string{true: "viewer", false: "editor"}[c.shape.Method == "GET"], "shape": toJSON(c.shape), "created_by": mahin.uid, "created_at": now - 4*86400, "updated_at": now - 4*86400}); err != nil {
			return err
		}
	}
	for table, rows := range map[string][]Row{
		"notices": {{"title": "Stocktaking on Friday morning", "connection": "practice", "hold": 0, "until": time.Now().UTC().AddDate(0, 0, 9).Format("2006-01-02"), "text": "Counts can be off until noon. Ask Mahin before you promise more than ten pieces."}},
		"runbooks": {
			{"title": "Invoices above 500", "word": "invoice", "text": "Up to 500 goes out by itself.\nAbove that, read the slip again: client, amount, due date.\nHotels get 30 days: due=+30d"},
			{"title": "When an order is refused", "word": "order", "text": "Mostly there are not enough pieces. Look with /stock first."},
		},
	} {
		for _, r := range rows {
			r["workspace_id"], r["created_by"], r["created_at"], r["updated_at"] = ws, mahin.uid, now-3*86400, now-3*86400
			if _, err := a.DB.Insert(table, r); err != nil {
				return err
			}
		}
	}
	for i, p := range [][4]string{
		{"what-a-slip-is-for", "What a slip is for", "Why a change stops once before it is sent, and why that takes less time than it sounds.", "A form with thirty fields hides the three that matter. A script hides all of them. A slip shows what will be sent, to whom, and with which values, and it does so in the same place every time.\n\nReading it takes a few seconds. Finding out later which script changed two hundred prices takes an afternoon.\n\nFor small everyday actions a manager can agree in advance, with an amount and a number a day. The slip is written all the same, so the log stays complete."},
		{"we-do-not-know-is-an-answer", "We do not know is an answer", "What happens when the line goes dead between sending and hearing back.", "A request leaves the building and the connection breaks. Did the invoice get written? From this side of the line nobody can tell.\n\nSome programs try again and hope. That is how a client gets two invoices. Others report an error, and somebody writes the invoice by hand, with the same result.\n\nCountersign writes unknown on the slip and asks a person to look. If the other system supports a sending key, the same request can go out once more under the same key. That is a decision, so a person makes it."},
	} {
		if _, err := a.DB.Insert("posts", Row{"slug": p[0], "title": p[1], "summary": p[2], "body": p[3], "created_at": now - int64(3+i*8)*86400}); err != nil {
			return err
		}
	}
	return nil
}
