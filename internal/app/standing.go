package app

import (
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/imranbru99/slashy-ai-alternative-source-code/internal/action"
	"github.com/imranbru99/slashy-ai-alternative-source-code/internal/platform"
)

// micros writes an amount in millionths as people write it.
func micros(n int64) string {
	s := fmt.Sprintf("%d.%06d", n/1e6, n%1e6)
	for len(s) > 3 && s[len(s)-1] == '0' && s[len(s)-3] != '.' {
		s = s[:len(s)-1]
	}
	if len(s) > 3 && s[len(s)-3:] == ".00" {
		s = s[:len(s)-3]
	}
	return s
}

func (s *service) standingRoutes() {
	a := s.a
	page := func(c *ctx, why string) error {
		list, err := a.DB.All("SELECT t.*, c.word, c.title, c.rev AS now_cmd, n.rev AS now_conn, u.name AS person, g.name AS giver, (SELECT COUNT(*) FROM standing_uses x WHERE x.standing_id=t.id AND x.day=?) AS today, (SELECT COALESCE(SUM(amount),0) FROM standing_uses x WHERE x.standing_id=t.id AND x.day=?) AS today_sum, (SELECT COUNT(*) FROM standing_uses x WHERE x.standing_id=t.id) AS uses FROM standing t JOIN commands c ON c.id=t.command_id JOIN connections n ON n.id=c.connection_id LEFT JOIN users u ON u.id=t.user_id LEFT JOIN users g ON g.id=t.created_by WHERE t.workspace_id=? ORDER BY t.id DESC", time.Now().UTC().Format("2006-01-02"), time.Now().UTC().Format("2006-01-02"), c.WSID())
		if err != nil {
			return err
		}
		for _, r := range list {
			r["max"], r["sum"], r["spent"] = micros(r.I("amount_max")), micros(r.I("sum_day")), micros(r.I("today_sum"))
			switch {
			case r.S("status") != "active":
				r["state"] = "ended"
			case r.I("until") <= platform.Now():
				r["state"] = "expired"
			case r.I("cmd_rev") != r.I("now_cmd") || r.I("conn_rev") != r.I("now_conn"):
				r["state"] = "void"
			default:
				r["state"] = "active"
			}
		}
		cmds, err := a.DB.All("SELECT * FROM commands WHERE workspace_id=? AND change=1 AND risky=0 AND status='on' ORDER BY word", c.WSID())
		if err != nil {
			return err
		}
		people, err := a.DB.All("SELECT u.id, u.name FROM members m JOIN users u ON u.id=m.user_id WHERE m.workspace_id=? AND m.role<>'viewer' ORDER BY u.name", c.WSID())
		if err != nil {
			return err
		}
		return c.Render("standing", Row{"Title": "Standing approvals", "List": list, "Commands": cmds, "People": people, "Why": why, "Until": time.Now().UTC().AddDate(0, 1, 0).Format("2006-01-02"), "Last": time.Now().UTC().AddDate(1, 0, 0).Format("2006-01-02")})
	}
	a.Member("GET /app/standing", "editor", func(c *ctx) error { return page(c, "") })
	a.Member("POST /app/standing", "manager", func(c *ctx) error {
		cmd, conn, err := s.command(c.WSID(), c.F("word"))
		if err != nil {
			return page(c, "Choose a command.")
		}
		if !cmd.B("change") || cmd.B("risky") {
			return page(c, "Reading needs no approval, and a risky command always needs two people.")
		}
		per, _ := strconv.ParseInt(c.F("per_day"), 10, 64)
		if per < 1 || per > 1000 {
			return page(c, "Choose between 1 and 1,000 requests a day.")
		}
		until, err := time.Parse("2006-01-02", c.F("until"))
		if err != nil || until.Before(time.Now().UTC().Truncate(24*time.Hour)) || until.After(time.Now().UTC().AddDate(1, 0, 1)) {
			return page(c, "The last day has to be between today and one year from now.")
		}
		r := Row{"workspace_id": c.WSID(), "command_id": cmd.I("id"), "cmd_rev": cmd.I("rev"), "conn_rev": conn.I("rev"), "per_day": per, "until": until.Add(24 * time.Hour).Unix(), "auto": b2i(c.F("auto") != ""), "created_by": c.UID(), "created_at": platform.Now()}
		for k, to := range map[string]string{"amount_max": "amount_max", "sum_day": "sum_day"} {
			if v := c.F(k); v != "" {
				n, ok := action.Micros(v)
				if !ok || n <= 0 {
					return page(c, "Write an amount such as 500 or 49.50.")
				}
				if cmd.S("amount_field") == "" {
					return page(c, "/"+cmd.S("word")+" has no field that counts as its amount. Choose one in the command first.")
				}
				r[to] = n
			}
		}
		if f := c.F("only_field"); f != "" {
			fields := shapeOf(cmd).Fields
			i := slices.IndexFunc(fields, func(x action.Field) bool { return x.Name == f && !x.Hidden })
			if i < 0 {
				return page(c, "/"+cmd.S("word")+" has no field “"+platform.Trunc(40, f)+"”.")
			}
			out, _, err := s.resolve(who(c, "person"), action.Command{Fields: fields[i : i+1]}, map[string]string{f: c.F("only_value")})
			if err != nil {
				return page(c, err.Error())
			}
			v, bad := action.Fill(fields[i:i+1], out, time.Now().UTC())
			if len(bad) > 0 || v[f] == "" {
				return page(c, "The value for "+f+" does not fit. "+bad[f])
			}
			r["only_field"], r["only_value"] = f, v[f]
		}
		if x := c.F("person"); x != "" && x != "0" {
			id, _ := strconv.ParseInt(x, 10, 64)
			if a.DB.Int("SELECT COUNT(*) FROM members WHERE workspace_id=? AND user_id=?", c.WSID(), id) == 0 {
				return page(c, "Choose a person of this workspace.")
			}
			r["user_id"] = id
		}
		if _, err := a.DB.Insert("standing", r); err != nil {
			return err
		}
		c.Audit("standing.give", "/"+cmd.S("word"))
		return c.Go("/app/standing", "From now on, /"+cmd.S("word")+" goes out without a question within these limits.")
	})
	a.Member("POST /app/standing/{id}/end", "manager", func(c *ctx) error {
		n, err := a.DB.Changed("UPDATE standing SET status='ended' WHERE id=? AND workspace_id=? AND status='active'", c.ID("id"), c.WSID())
		if err != nil {
			return err
		}
		if n == 0 {
			return platform.ErrNotFound
		}
		c.Audit("standing.end", strconv.FormatInt(c.ID("id"), 10))
		return c.Go("/app/standing", "The approval has ended.")
	})
}
