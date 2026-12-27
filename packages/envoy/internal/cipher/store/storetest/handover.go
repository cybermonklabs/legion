package storetest

import (
	"bytes"
	"context"
	"fmt"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

type handover struct {
	mu       sync.Mutex
	begun    bool
	own      bool
	mark     string
	learning bool
	template *pristine
	idle     []lent
}

type lent struct {
	name       string
	newestRole uint32
}

type pristine struct {
	state     map[string]string
	read      string
	seeds     []seed
	sequences string
}

type seed struct {
	table, read, state string
	rows               []byte
}

var databases handover

var rewritten atomic.Int64

func (h *handover) lend(t testing.TB, admin *testdb.AdminPool, server url.URL, template string, set []string) string {
	t.Helper()
	if !h.begin(t, admin) {
		return admin.DatabaseOn(t, template, "broker_test", set...)
	}
	database, reused := h.reuse(t, admin, server)
	if !reused {
		database = h.copyTemplate(t, admin, server, template)
	}
	t.Cleanup(func() {
		if t.Failed() {
			admin.Drop(t, database.name)
			return
		}
		h.mu.Lock()
		defer h.mu.Unlock()
		h.idle = append(h.idle, database)
	})
	return testdb.DatabaseURL(server, database.name, set...)
}

func (h *handover) begin(t testing.TB, admin *testdb.AdminPool) (own bool) {
	t.Helper()
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.begun {
		return h.own
	}
	var data string
	admin.Do(t, lockDatabase, func(conn *pgx.Conn, _ string) {
		if err := conn.QueryRow(context.Background(), `select pg_current_xact_id()::xid::text,
			coalesce((select setting from pg_settings where name = 'data_directory'), '')`).Scan(&h.mark, &data); err != nil {
			t.Fatalf("read the server before the first test database: %v", err)
		}
	})
	action := os.Getenv("TEST_TMPDIR")
	within, err := filepath.Rel(action, data)
	h.own = action != "" && data != "" && err == nil && filepath.IsLocal(within)
	h.begun = true
	return h.own
}

func (h *handover) copyTemplate(t testing.TB, admin *testdb.AdminPool, server url.URL, template string) lent {
	t.Helper()
	database := lent{name: admin.Create(t, template, "broker_test")}
	admin.Do(t, database.name, func(conn *pgx.Conn, _ string) {
		if err := conn.QueryRow(context.Background(), newestRole).Scan(&database.newestRole); err != nil {
			t.Fatalf("read the server's newest role: %v", err)
		}
	})
	h.mu.Lock()
	first := !h.learning
	h.learning = true
	h.mu.Unlock()
	if !first {
		return database
	}
	ctx, cancel := untilGiveUp(t)
	defer cancel()
	defer testdb.Cost("learn", database.name, time.Now(), "")
	state, err := readPristine(ctx, testdb.DatabaseURL(server, database.name), h.mark)
	if err != nil {
		t.Fatalf("read the template's state on its first copy: %v", err)
	}
	openSessions(ctx, t, admin, database.name, testdb.NoDeadlineConnectTimeout)
	h.mu.Lock()
	defer h.mu.Unlock()
	h.template = state
	return database
}

func (h *handover) reuse(t testing.TB, admin *testdb.AdminPool, server url.URL) (lent, bool) {
	t.Helper()
	for {
		h.mu.Lock()
		if h.template == nil || len(h.idle) == 0 {
			h.mu.Unlock()
			return lent{}, false
		}
		database := h.idle[0]
		h.idle = h.idle[1:]
		h.mu.Unlock()
		began := time.Now()
		refused := h.template.handOn(t, admin, server, &database)
		testdb.Cost("hand-over", database.name, began, fmt.Sprintf("%d relations rewritten; %s", rewritten.Swap(0), refused))
		if refused == "" {
			return database, true
		}
		t.Logf("storetest: %s goes to no other test: %s", database.name, refused)
		admin.Drop(t, database.name)
	}
}

func (p *pristine) handOn(t testing.TB, admin *testdb.AdminPool, server url.URL, database *lent) (refused string) {
	t.Helper()
	ctx, cancel := untilGiveUp(t)
	defer cancel()
	if left := openSessions(ctx, t, admin, database.name, time.Second); left != 0 {
		return fmt.Sprintf("the test before left %d session(s) open in it", left)
	}
	next, err := testdb.NewDatabaseName("broker_test")
	if err != nil {
		return err.Error()
	}
	admin.Do(t, database.name, func(conn *pgx.Conn, _ string) {
		_, err = conn.Exec(ctx, "alter database "+pgx.Identifier{database.name}.Sanitize()+" rename to "+pgx.Identifier{next}.Sanitize())
	})
	if err != nil {
		return "rename it: " + err.Error()
	}
	database.name = next
	if refused := p.reset(ctx, testdb.DatabaseURL(server, next), database.newestRole); refused != "" {
		return refused
	}
	openSessions(ctx, t, admin, next, testdb.NoDeadlineConnectTimeout)
	return ""
}

func (p *pristine) reset(ctx context.Context, databaseURL string, roleBefore uint32) (refused string) {
	conn, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		return "connect to it: " + err.Error()
	}
	defer conn.Close(ctx)
	if err := p.restore(ctx, conn); err != nil {
		return err.Error()
	}
	state, err := readState(ctx, conn, p.read)
	if err != nil {
		return err.Error()
	}
	var role uint32
	if err := conn.QueryRow(ctx, newestRole).Scan(&role); err != nil {
		return "read the server's newest role: " + err.Error()
	}
	if role > roleBefore {
		return "a role was created while the test before held it"
	}
	return difference(p.state, state)
}

const newestRole = "select max(oid) from pg_authid"

const withRows = "from pg_class where oid >= 16384 and relkind in ('r', 'm') and pg_relation_size(oid) > 0"

func (p *pristine) restore(ctx context.Context, conn *pgx.Conn) error {
	tx, err := conn.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin the reset: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := tx.Exec(ctx, "set local session_replication_role = replica"); err != nil {
		return fmt.Errorf("turn the triggers off: %w", err)
	}
	unchanged := []string{}
	for _, seed := range p.seeds {
		var state *string
		if err := tx.QueryRow(ctx, seed.read).Scan(&state); err != nil {
			return fmt.Errorf("read the rows of %s: %w", seed.table, err)
		}
		if state != nil && *state == seed.state {
			unchanged = append(unchanged, seed.table)
		}
	}
	var written *string
	if err := tx.QueryRow(ctx, "select string_agg(oid::regclass::text, ', ') "+withRows+" and oid::regclass::text <> all($1::text[])", unchanged).Scan(&written); err != nil {
		return fmt.Errorf("list the tables with rows: %w", err)
	}
	if written != nil {
		if _, err := tx.Exec(ctx, "truncate "+*written+" cascade"); err != nil {
			return fmt.Errorf("empty the tables: %w", err)
		}
	}
	for _, seed := range p.seeds {
		var empty bool
		if err := tx.QueryRow(ctx, "select pg_relation_size($1::text::regclass) = 0", seed.table).Scan(&empty); err != nil {
			return fmt.Errorf("read the size of %s: %w", seed.table, err)
		}
		if !empty {
			continue
		}
		if _, err := conn.PgConn().CopyFrom(ctx, bytes.NewReader(seed.rows), "copy "+seed.table+" from stdin"); err != nil {
			return fmt.Errorf("write the template's rows of %s: %w", seed.table, err)
		}
	}
	if p.sequences != "" {
		if _, err := tx.Exec(ctx, p.sequences); err != nil {
			return fmt.Errorf("set the sequences: %w", err)
		}
	}
	var files int64
	if err := tx.QueryRow(ctx, "select count(*) from pg_class where xmin = pg_current_xact_id()::xid").Scan(&files); err != nil {
		return err
	}
	rewritten.Store(files)
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit the reset: %w", err)
	}
	for _, statement := range []string{"select pg_stat_force_next_flush()", "select pg_stat_reset()"} {
		if _, err := conn.Exec(ctx, statement); err != nil {
			return fmt.Errorf("reset the statistics counters: %w", err)
		}
	}
	return nil
}

func readPristine(ctx context.Context, databaseURL, mark string) (*pristine, error) {
	conn, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		return nil, err
	}
	defer conn.Close(ctx)
	p := &pristine{}
	rows, err := conn.Query(ctx, "select oid::regclass::text, format('select md5(string_agg(t::text, chr(10) order by t::text)) from %s t', oid::regclass) "+withRows+" order by oid")
	if err != nil {
		return nil, err
	}
	p.seeds, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (seed, error) {
		var s seed
		err := row.Scan(&s.table, &s.read)
		return s, err
	})
	if err != nil {
		return nil, fmt.Errorf("list the tables with rows: %w", err)
	}
	if err := conn.QueryRow(ctx, stateStatement, mark).Scan(&p.read); err != nil {
		return nil, fmt.Errorf("compose the statement that reads the state: %w", err)
	}
	for i := range p.seeds {
		s := &p.seeds[i]
		if err := conn.QueryRow(ctx, s.read).Scan(&s.state); err != nil {
			return nil, fmt.Errorf("read the rows of %s: %w", s.table, err)
		}
		var out bytes.Buffer
		if _, err := conn.PgConn().CopyTo(ctx, &out, "copy "+s.table+" to stdout"); err != nil {
			return nil, fmt.Errorf("copy the rows of %s: %w", s.table, err)
		}
		s.rows = out.Bytes()
		p.read += " union all select 'rows of " + s.table + "', (" + s.read + ")"
	}
	rows, err = conn.Query(ctx, "select oid::regclass::text from pg_class where oid >= 16384 and relkind = 'S' order by oid")
	if err != nil {
		return nil, err
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("list the sequences: %w", err)
	}
	var set []string
	for _, name := range names {
		var call string
		if err := conn.QueryRow(ctx, "select format('setval(%L, %s, %L)', $1::text, last_value, is_called) from "+name, name).Scan(&call); err != nil {
			return nil, fmt.Errorf("read the sequence %s: %w", name, err)
		}
		set = append(set, call)
		p.read += " union all select 'sequence " + name + "', last_value || ' ' || is_called from " + name
	}
	if len(set) != 0 {
		p.sequences = "select " + strings.Join(set, ", ")
	}
	p.state, err = readState(ctx, conn, p.read)
	return p, err
}

var stateStatement = `select string_agg(part, ' union all ') from (
	select format('select %L, count(*) || '' rows, '' || count(*) filter (where age(xmin) <= age(%L::xid)) || '' written since the template'' from pg_catalog.%I',
		relname, $1::text, relname) as part
	from pg_class
	where relnamespace = 'pg_catalog'::regnamespace and relkind = 'r' and not relisshared and relname not in ('pg_class', 'pg_statistic')
	union all
	select format('select ''pg_class'', count(*) || '' rows, '' || count(*) filter (where age(xmin) <= age(%L::xid)) || '' written since the template'' from pg_catalog.pg_class where oid < 16384', $1::text)
	union all
	select 'select ''pg_statistic'', count(*) || '' rows'' from pg_catalog.pg_statistic where starelid >= 16384'
	union all
	select format('select ''relations'', md5(string_agg(row(%s)::text, '' '' order by oid)) from pg_catalog.pg_class where oid >= 16384',
		string_agg(quote_ident(attname), ', ' order by attnum))
	from pg_attribute
	where attrelid = 'pg_class'::regclass and attnum > 0 and attname not in ('relfilenode', 'relfrozenxid', 'relminmxid')
	union all
	select 'select ''tables with rows'', string_agg(oid::regclass::text, '', '' order by oid) ` + strings.ReplaceAll(withRows, "'", "''") + `'
	union all
	select 'select ''database'', row(datdba, datistemplate, datallowconn, datconnlimit, dattablespace, datacl,
		(select array_agg(setrole || '' '' || setconfig::text order by setrole) from pg_db_role_setting where setdatabase = d.oid),
		(select count(*) from pg_shdepend where dbid = d.oid))::text from pg_database d where datname = current_database()'
) parts`

func readState(ctx context.Context, conn *pgx.Conn, statement string) (map[string]string, error) {
	rows, err := conn.Query(ctx, statement)
	if err != nil {
		return nil, fmt.Errorf("read the state: %w", err)
	}
	state := map[string]string{}
	var part string
	var is *string
	if _, err := pgx.ForEachRow(rows, []any{&part, &is}, func() error {
		state[part] = "nothing"
		if is != nil {
			state[part] = *is
		}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the state: %w", err)
	}
	return state, nil
}

func difference(template, now map[string]string) string {
	var differs []string
	for _, part := range slices.Sorted(maps.Keys(template)) {
		if template[part] != now[part] {
			differs = append(differs, fmt.Sprintf("%s: %s, and the template has %s", part, now[part], template[part]))
		}
	}
	return strings.Join(differs, "; ")
}

func openSessions(ctx context.Context, t testing.TB, admin *testdb.AdminPool, name string, wait time.Duration) (left int) {
	t.Helper()
	for waited, pause := time.Duration(0), time.Millisecond; ; waited, pause = waited+pause, 2*pause {
		admin.Do(t, name, func(conn *pgx.Conn, _ string) {
			if err := conn.QueryRow(ctx, "select count(*) from pg_stat_activity where datname = $1 and backend_type = 'client backend'", name).Scan(&left); err != nil {
				t.Fatalf("count the sessions in %s: %v", name, err)
			}
		})
		if left == 0 || waited >= wait {
			return left
		}
		time.Sleep(pause)
	}
}

func untilGiveUp(t testing.TB) (context.Context, context.CancelFunc) {
	if end, bounded := testwait.GiveUpAt(t); bounded {
		return context.WithDeadline(context.Background(), end)
	}
	return context.WithCancel(context.Background())
}
