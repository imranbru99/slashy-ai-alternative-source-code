package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/imranbru99/slashy-ai-alternative-source-code/internal/action"
	"github.com/imranbru99/slashy-ai-alternative-source-code/internal/agent"
	"github.com/imranbru99/slashy-ai-alternative-source-code/internal/openapi"
	"github.com/imranbru99/slashy-ai-alternative-source-code/internal/platform"
)

type (
	// Row is a database record.
	Row = platform.Row
	ctx = platform.Ctx
)

// A slip is one request to another system, from the first draft to its outcome.
// rev counts changes of a connection or a command that alter what is sent. A slip
// remembers both numbers and becomes invalid when one of them moves on.
const schema = `
CREATE TABLE IF NOT EXISTS connections(id INTEGER PRIMARY KEY AUTOINCREMENT, workspace_id INTEGER NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE, name TEXT NOT NULL, slug TEXT NOT NULL, base TEXT NOT NULL, kind TEXT NOT NULL DEFAULT 'outside', auth TEXT NOT NULL DEFAULT 'none', auth_name TEXT NOT NULL DEFAULT '', auth_user TEXT NOT NULL DEFAULT '', secret TEXT NOT NULL DEFAULT '', secret_host TEXT NOT NULL DEFAULT '', token_url TEXT NOT NULL DEFAULT '', scope TEXT NOT NULL DEFAULT '', status TEXT NOT NULL DEFAULT 'active', rev INTEGER NOT NULL DEFAULT 1, created_by INTEGER NOT NULL, created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL, UNIQUE(workspace_id,slug));
CREATE TABLE IF NOT EXISTS descriptions(connection_id INTEGER PRIMARY KEY REFERENCES connections(id) ON DELETE CASCADE, title TEXT NOT NULL, ops TEXT NOT NULL, n INTEGER NOT NULL, skipped INTEGER NOT NULL DEFAULT 0, created_at INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS commands(id INTEGER PRIMARY KEY AUTOINCREMENT, workspace_id INTEGER NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE, connection_id INTEGER NOT NULL REFERENCES connections(id) ON DELETE CASCADE, op TEXT NOT NULL DEFAULT '', word TEXT NOT NULL, title TEXT NOT NULL, help TEXT NOT NULL DEFAULT '', change INTEGER NOT NULL, risky INTEGER NOT NULL DEFAULT 0, role TEXT NOT NULL, shape TEXT NOT NULL, answer_rows TEXT NOT NULL DEFAULT '', answer_cols TEXT NOT NULL DEFAULT '[]', undo_id INTEGER NOT NULL DEFAULT 0, undo_map TEXT NOT NULL DEFAULT '{}', amount_field TEXT NOT NULL DEFAULT '', status TEXT NOT NULL DEFAULT 'on', rev INTEGER NOT NULL DEFAULT 1, created_by INTEGER NOT NULL, created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL, UNIQUE(workspace_id,word));
CREATE TABLE IF NOT EXISTS slips(id INTEGER PRIMARY KEY AUTOINCREMENT, workspace_id INTEGER NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE, command_id INTEGER NOT NULL, connection_id INTEGER NOT NULL, cmd_rev INTEGER NOT NULL, conn_rev INTEGER NOT NULL, word TEXT NOT NULL, title TEXT NOT NULL, place TEXT NOT NULL, user_id INTEGER NOT NULL, origin TEXT NOT NULL DEFAULT 'person', origin_name TEXT NOT NULL DEFAULT '', status TEXT NOT NULL, change INTEGER NOT NULL, risky INTEGER NOT NULL, line TEXT NOT NULL, input TEXT NOT NULL, names TEXT NOT NULL DEFAULT '{}', request TEXT NOT NULL, shown TEXT NOT NULL, hidden TEXT NOT NULL DEFAULT '', mark TEXT NOT NULL, idem TEXT NOT NULL DEFAULT '', first_by INTEGER NOT NULL DEFAULT 0, first_at INTEGER, second_by INTEGER NOT NULL DEFAULT 0, second_at INTEGER, standing_id INTEGER NOT NULL DEFAULT 0, tries INTEGER NOT NULL DEFAULT 0, code INTEGER NOT NULL DEFAULT 0, millis INTEGER NOT NULL DEFAULT 0, outcome TEXT NOT NULL DEFAULT '', answer TEXT NOT NULL DEFAULT '', undo_of INTEGER NOT NULL DEFAULT 0, run_id INTEGER NOT NULL DEFAULT 0, step INTEGER NOT NULL DEFAULT 0, created_at INTEGER NOT NULL, expires_at INTEGER NOT NULL DEFAULT 0, sent_at INTEGER, ended_at INTEGER);
CREATE INDEX IF NOT EXISTS ix_slips ON slips(workspace_id,user_id,id);
CREATE INDEX IF NOT EXISTS ix_slips_status ON slips(status,workspace_id);
CREATE UNIQUE INDEX IF NOT EXISTS ux_slips_run ON slips(run_id,step) WHERE run_id>0;
CREATE UNIQUE INDEX IF NOT EXISTS ux_slips_undo ON slips(undo_of) WHERE undo_of>0 AND status IN ('waiting','second','sending','done','unknown');
CREATE TABLE IF NOT EXISTS standing(id INTEGER PRIMARY KEY AUTOINCREMENT, workspace_id INTEGER NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE, command_id INTEGER NOT NULL REFERENCES commands(id) ON DELETE CASCADE, cmd_rev INTEGER NOT NULL, conn_rev INTEGER NOT NULL, user_id INTEGER NOT NULL DEFAULT 0, auto INTEGER NOT NULL DEFAULT 0, amount_max INTEGER NOT NULL DEFAULT 0, sum_day INTEGER NOT NULL DEFAULT 0, per_day INTEGER NOT NULL, only_field TEXT NOT NULL DEFAULT '', only_value TEXT NOT NULL DEFAULT '', until INTEGER NOT NULL, status TEXT NOT NULL DEFAULT 'active', created_by INTEGER NOT NULL, created_at INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS standing_uses(id INTEGER PRIMARY KEY AUTOINCREMENT, workspace_id INTEGER NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE, standing_id INTEGER NOT NULL REFERENCES standing(id) ON DELETE CASCADE, slip_id INTEGER NOT NULL UNIQUE, day TEXT NOT NULL, amount INTEGER NOT NULL DEFAULT 0, created_at INTEGER NOT NULL);
CREATE INDEX IF NOT EXISTS ix_uses ON standing_uses(standing_id,day);
CREATE TABLE IF NOT EXISTS chains(id INTEGER PRIMARY KEY AUTOINCREMENT, workspace_id INTEGER NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE, word TEXT NOT NULL, title TEXT NOT NULL, help TEXT NOT NULL DEFAULT '', steps TEXT NOT NULL, status TEXT NOT NULL DEFAULT 'on', created_by INTEGER NOT NULL, created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL, UNIQUE(workspace_id,word));
CREATE TABLE IF NOT EXISTS chainruns(id INTEGER PRIMARY KEY AUTOINCREMENT, workspace_id INTEGER NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE, chain_id INTEGER NOT NULL, word TEXT NOT NULL, title TEXT NOT NULL, steps TEXT NOT NULL, input TEXT NOT NULL, user_id INTEGER NOT NULL, origin TEXT NOT NULL, origin_name TEXT NOT NULL DEFAULT '', status TEXT NOT NULL, note TEXT NOT NULL DEFAULT '', created_at INTEGER NOT NULL, ended_at INTEGER);
CREATE INDEX IF NOT EXISTS ix_chainruns ON chainruns(workspace_id,id);
CREATE TABLE IF NOT EXISTS schedules(id INTEGER PRIMARY KEY AUTOINCREMENT, workspace_id INTEGER NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE, user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE, line TEXT NOT NULL, every TEXT NOT NULL, clock TEXT NOT NULL, day INTEGER NOT NULL DEFAULT 1, zone TEXT NOT NULL, next_at INTEGER NOT NULL, last_at INTEGER, status TEXT NOT NULL DEFAULT 'on', note TEXT NOT NULL DEFAULT '', created_at INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS hooks(id INTEGER PRIMARY KEY AUTOINCREMENT, workspace_id INTEGER NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE, user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE, name TEXT NOT NULL, token TEXT NOT NULL UNIQUE, secret TEXT NOT NULL, line TEXT NOT NULL, status TEXT NOT NULL DEFAULT 'on', note TEXT NOT NULL DEFAULT '', last_at INTEGER, created_at INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS hook_seen(hook_id INTEGER NOT NULL REFERENCES hooks(id) ON DELETE CASCADE, delivery TEXT NOT NULL, result TEXT NOT NULL DEFAULT '', created_at INTEGER NOT NULL, PRIMARY KEY(hook_id,delivery));
CREATE TABLE IF NOT EXISTS deskprefs(workspace_id INTEGER PRIMARY KEY REFERENCES workspaces(id) ON DELETE CASCADE, keep_days INTEGER NOT NULL DEFAULT 90);
`

type service struct {
	a      *platform.App
	gate   chan struct{} // how many requests are out at the same time
	looks  *cache        // choices from other systems
	tokens *cache        // access tokens of OAuth connections, only in memory
	runs   keyed         // one worker for each chain run
}

func newService(a *platform.App) *service {
	return &service{a: a, gate: make(chan struct{}, 24), looks: newCache(), tokens: newCache()}
}

// Setup registers modules, pages and background work.
func Setup(bg context.Context, a *platform.App) error {
	s := newService(a)
	for _, m := range modules() {
		if err := a.AddResource(m); err != nil {
			return err
		}
	}
	for _, q := range []string{schema, practiceSchema} {
		if _, err := a.DB.Exec(q); err != nil {
			return err
		}
	}
	s.deskRoutes()
	s.slipRoutes()
	s.connectionRoutes()
	s.commandRoutes()
	s.chainRoutes()
	s.standingRoutes()
	s.timeRoutes()
	s.hookRoutes()
	s.practiceRoutes()
	s.apiRoutes()
	a.Dashboard = s.desk
	a.Starter = s.starter
	if err := s.recover(); err != nil {
		return err
	}
	a.Every(bg, 15*time.Second, func(context.Context) { s.clock(time.Now()) })
	a.Every(bg, time.Minute, func(context.Context) { s.tidy(time.Now()) })
	return nil
}

func modules() []*platform.Resource {
	return []*platform.Resource{
		{Key: "runbooks", Title: "Runbooks", Singular: "runbook", Icon: "book", Order: "title", Desc: "How your team uses a command: when it is right, what to check first, whom to ask. The text stands next to the command.", Fields: []platform.Field{
			{Name: "title", Label: "Title", Type: "text", Required: true, List: true},
			{Name: "word", Label: "Command", Type: "text", Required: true, List: true, Help: "The word without the slash, for example refund."},
			{Name: "text", Label: "Text", Type: "textarea", Required: true},
		}, Check: func(c *ctx, r Row) error {
			r["word"] = strings.TrimPrefix(strings.ToLower(r.S("word")), "/")
			if !action.GoodWord(r.S("word")) {
				return fail("Write the word of a command, for example refund.")
			}
			if len(r.S("title")) > 120 || len(r.S("text")) > 6000 {
				return fail("A runbook can have a title of 120 and a text of 6,000 characters.")
			}
			return nil
		}},
		{Key: "notices", Title: "Notices", Singular: "notice", Icon: "bell", Write: "manager", Order: "id DESC", Desc: "What people should know before they act, such as a stocktaking or an outage. A notice can hold back changes until it ends.", Fields: []platform.Field{
			{Name: "title", Label: "Notice", Type: "text", Required: true, List: true},
			{Name: "connection", Label: "Connection", Type: "text", List: true, Help: "The short name of a connection. Leave empty for all of them."},
			{Name: "hold", Label: "Hold back changes while this notice is on", Type: "bool", List: true},
			{Name: "until", Label: "Last day", Type: "date", List: true, Help: "Leave empty to keep it until you delete it. Days end at midnight UTC."},
			{Name: "text", Label: "More", Type: "textarea"},
		}, Check: func(c *ctx, r Row) error {
			r["connection"] = strings.ToLower(strings.TrimSpace(r.S("connection")))
			if x := r.S("connection"); x != "" && c.App.DB.Int("SELECT COUNT(*) FROM connections WHERE workspace_id=? AND slug=?", c.WSID(), x) == 0 {
				return fail("There is no connection with the short name “%s”.", platform.Trunc(40, x))
			}
			if len(r.S("title")) > 160 || len(r.S("text")) > 4000 {
				return fail("A notice can have 160 characters, and 4,000 more below.")
			}
			return nil
		}},
	}
}

func fail(f string, a ...any) error { return platform.UserError(fmt.Sprintf(f, a...)) }

// told makes a problem of the inner packages readable for the person.
func told(err error) error {
	var p action.Problem
	var q openapi.Problem
	if errors.As(err, &p) {
		return platform.UserError(p)
	}
	if errors.As(err, &q) {
		return platform.UserError(q)
	}
	return err
}

func (s *service) model(ws Row) agent.Model {
	t := 0.0
	if ws.S("llm_base") != "" && ws.S("llm_model") != "" {
		return agent.Model{Base: ws.S("llm_base"), Name: ws.S("llm_model"), Key: s.a.Open(ws.S("llm_key")), AllowPrivate: s.a.Cfg.AllowPrivateNet, Temperature: &t, MaxTokens: 1500}
	}
	return agent.Model{Base: s.a.Cfg.LLMBase, Name: s.a.Cfg.LLMModel, Key: s.a.Cfg.LLMKey, AllowPrivate: true, Temperature: &t, MaxTokens: 1500}
}

type query interface {
	Query(string, ...any) (*sql.Rows, error)
	Exec(string, ...any) (sql.Result, error)
}

func one(q query, text string, args ...any) (Row, error) {
	rs, err := q.Query(text, args...)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	cols, err := rs.Columns()
	if err != nil || !rs.Next() {
		return nil, errors.Join(err, rs.Err())
	}
	vals, ptrs, r := make([]any, len(cols)), make([]any, len(cols)), Row{}
	for i := range vals {
		ptrs[i] = &vals[i]
	}
	if err := rs.Scan(ptrs...); err != nil {
		return nil, err
	}
	for i, c := range cols {
		r[c] = vals[i]
	}
	return r, nil
}

func changed(q query, text string, args ...any) (int64, error) {
	r, err := q.Exec(text, args...)
	if err != nil {
		return 0, err
	}
	return r.RowsAffected()
}

// do runs fn in one transaction. The database lets only one writer in at a time.
// fn must use the query it is given and nothing else of the database.
func (s *service) do(fn func(query) error) error {
	t, err := s.a.DB.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = t.Rollback() }()
	if err := fn(t); err != nil {
		return err
	}
	return t.Commit()
}

// person is somebody on whose behalf a command runs.
type person struct {
	ws     Row
	uid    int64
	role   string
	zone   *time.Location
	origin string // person, api, schedule, event
	name   string // name of the schedule or the event
}

func place(zone string) *time.Location {
	l, err := time.LoadLocation(zone)
	if err != nil {
		return time.UTC
	}
	return l
}

func who(c *ctx, origin string) person {
	return person{ws: c.WS, uid: c.UID(), role: c.Role, zone: place(c.User.S("timezone")), origin: origin}
}

var ranks = map[string]int{"viewer": 1, "editor": 2, "manager": 3, "owner": 4}

func (p person) can(min string) bool { return ranks[p.role] >= max(1, ranks[min]) }

// member looks somebody up again for work that goes on without them.
func (s *service) member(ws, uid int64, origin, name string) (person, bool) {
	m, _ := s.a.DB.One("SELECT m.role, u.timezone FROM members m JOIN users u ON u.id=m.user_id AND u.status='active' WHERE m.workspace_id=? AND m.user_id=?", ws, uid)
	w, _ := s.a.DB.One("SELECT * FROM workspaces WHERE id=? AND status='active'", ws)
	if m == nil || w == nil {
		return person{}, false
	}
	return person{ws: w, uid: uid, role: m.S("role"), zone: place(m.S("timezone")), origin: origin, name: name}, true
}

// cache keeps small things for a short time.
type cache struct {
	mu sync.Mutex
	m  map[string]kept
}

type kept struct {
	v     any
	until time.Time
}

func newCache() *cache { return &cache{m: map[string]kept{}} }

func (c *cache) get(k string) (any, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	x, ok := c.m[k]
	return x.v, ok && time.Now().Before(x.until)
}

func (c *cache) put(k string, v any, d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.m) > 2000 {
		c.m = map[string]kept{}
	}
	c.m[k] = kept{v, time.Now().Add(d)}
}

// drop forgets everything whose key begins like this.
func (c *cache) drop(prefix string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for k := range c.m {
		if strings.HasPrefix(k, prefix) {
			delete(c.m, k)
		}
	}
}

// keyed gives every key a lock of its own.
type keyed struct {
	mu sync.Mutex
	m  map[int64]*waiters
}

type waiters struct {
	mu sync.Mutex
	n  int
}

func (k *keyed) lock(id int64) func() {
	k.mu.Lock()
	if k.m == nil {
		k.m = map[int64]*waiters{}
	}
	w := k.m[id]
	if w == nil {
		w = &waiters{}
		k.m[id] = w
	}
	w.n++
	k.mu.Unlock()
	w.mu.Lock()
	return func() {
		w.mu.Unlock()
		k.mu.Lock()
		if w.n--; w.n == 0 {
			delete(k.m, id)
		}
		k.mu.Unlock()
	}
}

func toJSON(v any) string { b, _ := json.Marshal(v); return string(b) }

func fromJSON[T any](s string) T {
	var v T
	_ = json.Unmarshal([]byte(s), &v)
	return v
}

func shapeOf(cmd Row) action.Command { return fromJSON[action.Command](cmd.S("shape")) }
