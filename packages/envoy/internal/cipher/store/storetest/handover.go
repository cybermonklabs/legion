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
	"strconv"
	"strings"
	"sync"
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
		if err := conn.QueryRow(context.Background(), "select max(oid) from pg_authid").Scan(&database.newestRole); err != nil {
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
		testdb.Cost("hand-over", database.name, began, refused)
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
	began := time.Now()
	left := openSessions(ctx, t, admin, database.name, time.Second)
	testdb.Cost("h.sessions", database.name, began, "")
	if left != 0 {
		return fmt.Sprintf("the test before left %d session(s) open in it", left)
	}
	began = time.Now()
	next, err := testdb.NewDatabaseName("broker_test")
	if err != nil {
		return err.Error()
	}
	admin.Do(t, database.name, func(conn *pgx.Conn, _ string) {
		_, err = conn.Exec(ctx, "alter database "+pgx.Identifier{database.name}.Sanitize()+" rename to "+pgx.Identifier{next}.Sanitize())
	})
	testdb.Cost("h.rename", database.name, began, "")
	if err != nil {
		return "rename it: " + err.Error()
	}
	database.name = next
	if refused := p.reset(ctx, testdb.DatabaseURL(server, next), database.newestRole); refused != "" {
		return refused
	}
	began = time.Now()
	openSessions(ctx, t, admin, next, testdb.NoDeadlineConnectTimeout)
	testdb.Cost("h.closed", next, began, "")
	return ""
}

func (p *pristine) reset(ctx context.Context, databaseURL string, roleBefore uint32) (refused string) {
	began := time.Now()
	conn, err := connectOnce(ctx, databaseURL)
	testdb.Cost("h.connect", "", began, "")
	if err != nil {
		return "connect to it: " + err.Error()
	}
	defer conn.Close(ctx)
	began = time.Now()
	emptied, err := p.restore(ctx, conn)
	testdb.Cost("h.restore", "", began, fmt.Sprintf("%d tables", len(emptied)))
	if err != nil {
		return err.Error()
	}
	read := p.read
	for _, table := range emptied {
		read += " union all select 'rows left in " + table + "', count(*)::text from " + table + " having count(*) > 0"
	}
	began = time.Now()
	state, err := readState(ctx, conn, read)
	testdb.Cost("h.state", "", began, "")
	if err != nil {
		return err.Error()
	}
	role, err := strconv.ParseUint(state[newestRole], 10, 32)
	if err != nil {
		return "read the server's newest role: " + err.Error()
	}
	if uint32(role) > roleBefore {
		return "a role was created while the test before held it"
	}
	state[newestRole] = p.state[newestRole]
	return difference(p.state, state)
}

const (
	newestRole = "newest role"
	withRows   = "from pg_class where oid >= 16384 and relkind in ('r', 'm') and pg_relation_size(oid) > 0"
	tenPages   = "from pg_class where oid >= 16384 and relkind in (''r'', ''m'') and pg_relation_size(oid) >= 10 * 8192"
)

func (p *pristine) restore(ctx context.Context, conn *pgx.Conn) (emptied []string, err error) {
	written, err := column(ctx, conn, "select oid::regclass::text "+withRows)
	if err != nil {
		return nil, fmt.Errorf("list the tables that hold rows: %w", err)
	}
	statements := "begin; set local session_replication_role = replica"
	var changed []seed
	var cleared []string
	for _, seed := range p.seeds {
		state, err := column(ctx, conn, seed.read)
		if err != nil {
			return nil, fmt.Errorf("read the rows of %s: %w", seed.table, err)
		}
		written = slices.DeleteFunc(written, func(table string) bool { return table == seed.table })
		if state[0] != seed.state {
			changed = append(changed, seed)
			cleared = append(cleared, seed.table)
		}
	}
	for _, table := range append(cleared, written...) {
		statements += "; delete from " + table
	}
	run := func(what, statements string) error {
		if _, err := conn.PgConn().Exec(ctx, statements).ReadAll(); err != nil {
			return fmt.Errorf("%s: %w", what, err)
		}
		return nil
	}
	if err := run("empty the tables", statements); err != nil {
		return nil, err
	}
	for _, seed := range changed {
		if _, err := conn.PgConn().CopyFrom(ctx, bytes.NewReader(seed.rows), "copy "+seed.table+" from stdin"); err != nil {
			return nil, fmt.Errorf("write the template's rows of %s: %w", seed.table, err)
		}
	}
	if err := run("set the sequences", p.sequences+"commit; select pg_stat_force_next_flush()"); err != nil {
		return nil, err
	}
	return written, run("reset the statistics counters", "select pg_stat_reset()")
}

func readPristine(ctx context.Context, databaseURL, mark string) (*pristine, error) {
	conn, err := connectOnce(ctx, databaseURL)
	if err != nil {
		return nil, err
	}
	defer conn.Close(ctx)
	composed, err := column(ctx, conn, stateStatement, mark)
	if err != nil {
		return nil, fmt.Errorf("compose the statement that reads the state: %w", err)
	}
	p := &pristine{read: composed[0]}
	tables, err := column(ctx, conn, "select oid::regclass::text "+withRows+" order by oid")
	if err != nil {
		return nil, fmt.Errorf("list the tables that hold rows: %w", err)
	}
	for _, table := range tables {
		s := seed{table: table, read: "select md5(coalesce(string_agg(t::text, chr(10) order by t::text), '')) from " + table + " t"}
		state, err := column(ctx, conn, s.read)
		if err != nil {
			return nil, fmt.Errorf("read the rows of %s: %w", table, err)
		}
		var rows bytes.Buffer
		if _, err := conn.PgConn().CopyTo(ctx, &rows, "copy "+table+" to stdout"); err != nil {
			return nil, fmt.Errorf("copy the rows of %s: %w", table, err)
		}
		s.state, s.rows = state[0], rows.Bytes()
		p.seeds = append(p.seeds, s)
		p.read += " union all select 'rows of " + table + "', (" + s.read + ")"
	}
	sequences, err := column(ctx, conn, "select oid::regclass::text from pg_class where oid >= 16384 and relkind = 'S' order by oid")
	if err != nil {
		return nil, fmt.Errorf("list the sequences: %w", err)
	}
	for _, sequence := range sequences {
		set, err := column(ctx, conn, "select format('select setval(%L, %s, %L); ', $1::text, last_value, is_called) from "+sequence, sequence)
		if err != nil {
			return nil, fmt.Errorf("read the sequence %s: %w", sequence, err)
		}
		p.sequences += set[0]
		p.read += " union all select 'sequence " + sequence + "', last_value || ' ' || is_called from " + sequence
	}
	p.state, err = readState(ctx, conn, p.read)
	return p, err
}

const stateStatement = `select string_agg(part, ' union all ') from (
	select format('select %L, count(*) || '' rows, '' || count(*) filter (where age(xmin) <= age(%L::xid)) || '' written since the template'' from pg_catalog.%I',
		relname, $1::text, relname) as part
	from pg_class
	where relnamespace = 'pg_catalog'::regnamespace and relkind = 'r' and not relisshared and relname <> 'pg_statistic'
	union all
	select 'select ''planner statistics'', (select count(*) from pg_statistic where starelid >= 16384) || '' columns, ''
		|| sum(relpages) || '' pages, '' || sum(reltuples) || '' rows, '' || sum(relallvisible) || '' all-visible''
		from pg_class where oid >= 16384'
	union all
	select 'select ''tables of 10 pages or more'', string_agg(oid::regclass::text, '', '') ` + tenPages + `'
	union all
	select 'select ''database'', row(datdba, datistemplate, datallowconn, datconnlimit, dattablespace, datacl,
		(select array_agg(setrole || '' '' || setconfig::text order by setrole) from pg_db_role_setting where setdatabase = d.oid),
		(select count(*) from pg_shdepend where dbid = d.oid))::text from pg_database d where datname = current_database()'
	union all
	select 'select ''` + newestRole + `'', max(oid)::text from pg_authid'
) parts`

func connectOnce(ctx context.Context, databaseURL string) (*pgx.Conn, error) {
	config, err := pgx.ParseConfig(databaseURL)
	if err != nil {
		return nil, err
	}
	config.DefaultQueryExecMode = pgx.QueryExecModeExec
	return pgx.ConnectConfig(ctx, config)
}

func column(ctx context.Context, conn *pgx.Conn, statement string, args ...any) ([]string, error) {
	rows, err := conn.Query(ctx, statement, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func readState(ctx context.Context, conn *pgx.Conn, statement string) (map[string]string, error) {
	rows, err := conn.Query(ctx, statement)
	if err != nil {
		return nil, fmt.Errorf("read the state: %w", err)
	}
	state := map[string]string{}
	var part string
	var is *string
	if _, err := pgx.ForEachRow(rows, []any{&part, &is}, func() error {
		state[part] = "none"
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
	parts := maps.Clone(template)
	maps.Copy(parts, now)
	var differs []string
	for _, part := range slices.Sorted(maps.Keys(parts)) {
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
