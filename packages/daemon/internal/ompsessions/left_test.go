package ompsessions

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/cybermonklabs/legion/packages/daemon/internal/platform/pg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg/testdb"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testtmp"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/lockwaittest"
)

const noOwnedServers = "the test cannot start a pinned PostgreSQL or PgBouncer. " +
	"It runs as a Bazel test target of this package (the left-setting matrix as ompsessions_left_settings_test, " +
	"the other four tests in ompsessions_test), whose env names the pinned PostgreSQL 16.16, PostgreSQL 18.7 and " +
	"PgBouncer 1.25.2 of //bazel/postgres in its runfiles."

const (
	leftRowHold = 150 * time.Millisecond
	leftPause   = 150 * time.Millisecond
)

const leftBound = 10 * time.Second

const leftShards = 3

const leftServerPort = 5432

func leftLogSettings(socketDir string) []string {
	return []string{
		"-c", "log_destination=jsonlog", "-c", "logging_collector=on", "-c", "log_directory=" + filepath.Join(socketDir, "log"),
		"-c", "log_filename=server.log", "-c", "log_rotation_age=0", "-c", "log_rotation_size=0",
		"-c", "log_min_duration_statement=0", "-c", "log_min_error_statement=error",
	}
}

const (
	poolSet   = "leftset"
	poolSet4  = "leftset4"
	poolSetRO = "leftset_ro"
)

type leftNames struct {
	client, lockedOut, database, readOnly string
}

var leftServerNames = leftNames{client: "legion_client", lockedOut: "left_locked_out", database: "leftset", readOnly: "leftset_ro"}

type leftServer struct {
	names                              leftNames
	admin, adminRO, maintenance        string
	client, clientRO, lockedOut        string
	pooled, pooled4, pooledRO, console string
	log, psql, socketDir               string
}

type postgresFixture struct {
	version, env string
}

var (
	postgres16 = postgresFixture{"16.16", postgres16Env}
	postgres18 = postgresFixture{"18.7", postgres18Env}
)

func startLeftServers(t *testing.T, fixtures ...postgresFixture) []leftServer {
	t.Helper()
	port := strconv.Itoa(leftServerPort)
	rootErr := refuseRoot(os.Getuid())
	servers := make([]leftServer, len(fixtures))
	startup := make([]struct {
		initdb  *ownedServer
		command *exec.Cmd
		running *ownedServer
	}, len(fixtures))
	for i, fixture := range fixtures {
		postgres := program(t, fixture.env, noOwnedServers)
		if rootErr != nil {
			t.Fatal(rootErr)
		}
		dir := testtmp.Dir(t, ".s.PGSQL."+port)
		direct := func(login, database string) string {
			address, err := socketURL(login, "", database, dir, port)
			if err != nil {
				t.Fatal(err)
			}
			return address
		}
		names, bin := leftServerNames, filepath.Dir(postgres)
		servers[i] = leftServer{
			names: names, admin: direct("postgres", names.database), adminRO: direct("postgres", names.readOnly),
			maintenance: direct("postgres", "postgres"), client: direct(names.client, names.database),
			clientRO: direct(names.client, names.readOnly), lockedOut: direct(names.lockedOut, names.database),
			log: filepath.Join(dir, "log", "server.json"), psql: filepath.Join(bin, "psql"), socketDir: dir,
		}
		data := filepath.Join(t.TempDir(), "data")
		initdb := exec.Command(filepath.Join(bin, "initdb"), "--pgdata="+data, "--username=postgres", "--auth=trust", "--encoding=UTF8",
			"--no-locale", "--no-sync", "--no-instructions")
		initdb.Env = append(os.Environ(), "TZ=UTC")
		startup[i].initdb = startOwned(t, "initdb of PostgreSQL "+fixture.version, syscall.SIGINT, initdb)
		startup[i].command = exec.Command(postgres, append([]string{
			"-D", data, "-p", port, "-c", "listen_addresses=", "-c", "unix_socket_directories=" + dir,
			"-c", "fsync=off", "-c", "full_page_writes=off",
		}, leftLogSettings(dir)...)...)
	}
	for i, fixture := range fixtures {
		initdb := startup[i].initdb
		testwait.Receive(t, initdb.what+" to finish", initdb.exited)
		if initdb.exit != nil {
			t.Fatalf("%s exited with %v; its log:\n%s", initdb.what, initdb.exit, initdb.output())
		}
		startup[i].running = startOwned(t, "PostgreSQL "+fixture.version, syscall.SIGINT, startup[i].command)
	}
	for i, fixture := range fixtures {
		server := servers[i]
		awaitConnection(t, startup[i].running, server.maintenance)
		prepareLeftServer(t, server)
		if version := postgresVersion(t, connectFor(t, server.maintenance)); version != fixture.version {
			t.Fatalf("the pinned server reported PostgreSQL %s, want %s", version, fixture.version)
		}
	}
	return servers
}

func startLeftPool(t *testing.T, server *leftServer) {
	t.Helper()
	names := server.names
	pgbouncer := program(t, pgbouncerEnv, noOwnedServers)
	poolDir := startPool(t, pgbouncer, poolTarget{
		host: server.socketDir, port: leftServerPort, auth: "trust", users: [][2]string{{"postgres", ""}}, admins: "postgres", lifo: true, ready: poolSet,
		entries: []poolEntry{
			{name: poolSet, database: names.database, user: "postgres", size: 1},
			{name: poolSet4, database: names.database, user: "postgres", size: 4},
			{name: poolSetRO, database: names.readOnly, user: "postgres", size: 1},
		},
	}, pool{mode: "transaction", lifetime: 3600, size: 1})
	through := func(entry string) string {
		address, err := poolURL("postgres", "", entry, poolDir)
		if err != nil {
			t.Fatal(err)
		}
		return address
	}
	server.pooled, server.pooled4, server.pooledRO, server.console = through(poolSet), through(poolSet4), through(poolSetRO), through("pgbouncer")
}

func noRightsRole(t *testing.T) string {
	t.Helper()
	for _, entry := range LeftSettings {
		if role, ok := strings.CutPrefix(entry.Left, "SET ROLE "); ok && entry.Name == "role" {
			return role
		}
	}
	t.Fatal("LeftSettings' role entry leaves no SET ROLE <role>, so the test cannot make the role it leaves")
	return ""
}

const (
	readOnlyID      = "left-read-only"
	readOnlySession = leftFolder + "/2026-11-27T11-00-00-000Z_" + readOnlyID + ".jsonl"
	readOnlyContent = "{\"type\":\"session\",\"version\":3,\"id\":\"left-read-only\"}\n{\"type\":\"message\",\"message\":{\"content\":\"schön\"}}\n"
)

var readOnlyAt = time.Date(2026, 11, 27, 11, 0, 0, 0, time.UTC).UnixMilli()

func prepareLeftServer(t *testing.T, s leftServer) {
	t.Helper()
	ctx := context.Background()
	n, noRights := s.names, noRightsRole(t)
	login := func(role string) string { return "CREATE ROLE " + role + " LOGIN" }
	run := func(address string, statements ...string) {
		t.Helper()
		conn, err := pgx.Connect(ctx, address)
		if err != nil {
			t.Fatalf("connect to prepare the server: %v", err)
		}
		defer func() { _ = conn.Close(ctx) }()
		for _, statement := range statements {
			if _, err := conn.Exec(ctx, statement); err != nil {
				t.Fatalf("prepare the server: %s: %v", statement, err)
			}
		}
	}
	run(s.maintenance, login(n.client), "CREATE ROLE "+noRights, "GRANT "+noRights+" TO "+n.client, login(n.lockedOut),
		"create database "+n.database+" strategy file_copy", testdb.WithoutJIT(n.database),
		"create database "+n.readOnly+" strategy file_copy", testdb.WithoutJIT(n.readOnly))
	schema := []string{"REVOKE ALL ON SCHEMA public FROM PUBLIC", "GRANT USAGE, CREATE ON SCHEMA public TO " + n.client}
	run(s.admin, schema...)
	run(s.adminRO, slices.Concat(schema, createTables, idTable, refTables, []string{
		"GRANT SELECT, INSERT, UPDATE, DELETE ON public.omp_session_files, public.omp_session_files_parts TO " + n.client,
		grantKeyTables(n.client),
		fmt.Sprintf("INSERT INTO public.omp_session_files (path, content, mtime_ms, byte_len) VALUES ('%s', '%s', %d, %d)",
			readOnlySession, readOnlyContent, readOnlyAt, len(readOnlyContent)),
		fmt.Sprintf("INSERT INTO public.omp_session_files_ids (path, session_id) VALUES ('%s', '%s')", readOnlySession, readOnlyID),
	})...)
	run(s.maintenance, "ALTER DATABASE "+n.readOnly+" SET default_transaction_read_only = on")
}

const leftFolder = podSessions + "/--legion-workspaces-left-setting--"

func leftSession(n int) (path, id string) {
	id = fmt.Sprintf("left-%03d", n)
	return leftFolder + "/2026-11-27T12-00-00-000Z_" + id + ".jsonl", id
}

var (
	leftAppended   = []byte("{\"type\":\"message\",\"message\":{\"content\":\"größer\"}}\n")
	leftReplaced   = []byte("{\"type\":\"session\",\"version\":3,\"id\":\"left\"}\n{\"type\":\"compaction\",\"summary\":\"über alles\"}\n")
	leftNUL        = []byte("{\"type\":\"session\"}\x00\n")
	leftFirstAt    = time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	leftAppendedAt = leftFirstAt.Add(time.Minute)
	leftReplacedAt = leftFirstAt.Add(2 * time.Minute)
)

var leftBlob = blobHash("left")

func leftFirst(id string) []byte {
	return []byte("{\"type\":\"session\",\"version\":3,\"id\":\"" + id + "\"}\n{\"type\":\"message\",\"message\":{\"content\":\"grüß dich\"}}\n" +
		imageLine(leftBlob))
}

var poolerResets = []string{"DateStyle", "client_encoding", "TimeZone", "standard_conforming_strings", "application_name", "IntervalStyle"}

type leftCase struct {
	name, entry, left, probe       string
	superuser, unrepairable, timed bool
}

func leftCases(has, timed map[string]bool, pooled bool) (cases []leftCase, lacks, resets []string) {
	for _, entry := range LeftSettings {
		c := leftCase{name: entry.Name, entry: entry.Name, left: entry.Left, timed: timed[entry.Name]}
		switch table, isTable := strings.CutPrefix(entry.Name, temporaryTable); {
		case isTable:
			c.probe = "(pg_catalog.to_regclass('pg_temp." + table + "') IS NOT NULL)::text"
		case entry.Name == "role":
			c.probe = "pg_catalog.current_setting('role')"
		case !has[entry.Name]:
			lacks = append(lacks, entry.Name)
			continue
		case pooled && slices.Contains(poolerResets, entry.Name):
			resets = append(resets, entry.Name)
			continue
		default:
			c.probe = "pg_catalog.current_setting('" + entry.Name + "')"
		}
		cases = append(cases, c)
	}
	return cases, lacks, resets
}

func userSettings(t *testing.T, conn *pgx.Conn) (has, timed map[string]bool) {
	t.Helper()
	rows, err := conn.Query(context.Background(), "SELECT name, coalesce(unit IN ('us', 'ms', 's', 'min', 'h', 'd'), false) "+
		"FROM pg_catalog.pg_settings WHERE context = 'user' ORDER BY name")
	if err != nil {
		t.Fatal(err)
	}
	type setting struct {
		name  string
		timed bool
	}
	settings, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (setting, error) {
		var s setting
		err := row.Scan(&s.name, &s.timed)
		return s, err
	})
	if err != nil {
		t.Fatal(err)
	}
	listed := map[string]bool{}
	for _, entry := range LeftSettings {
		listed[entry.Name] = true
	}
	has, timed = map[string]bool{}, map[string]bool{}
	var unlisted []string
	for _, s := range settings {
		has[s.name] = true
		timed[s.name] = s.timed
		if !listed[s.name] {
			unlisted = append(unlisted, s.name)
		}
	}
	if len(unlisted) > 0 {
		t.Fatalf("the server has %d parameters of context user that LeftSettings lacks, so another client can leave them and no case "+
			"holds the client under them: %s", len(unlisted), strings.Join(unlisted, ", "))
	}
	return has, timed
}

const (
	condOperations = "operations"
	condData       = "data"
	condTemp       = "temp"
	condApp        = "app"
	condIsolation  = "isolation"
	condPID        = "pid"
	condClosed     = "closed"
)

var leftConditions = []string{condOperations, condData, condTemp, condApp, condIsolation, condPID, condClosed}

type leftOutcome struct {
	checked  map[string]bool
	failures map[string][]string
}

func newLeftOutcome(conditions ...string) *leftOutcome {
	o := &leftOutcome{checked: map[string]bool{}, failures: map[string][]string{}}
	for _, condition := range conditions {
		o.checked[condition] = true
	}
	return o
}

func (o *leftOutcome) fail(condition, format string, args ...any) {
	o.checked[condition] = true
	o.failures[condition] = append(o.failures[condition], fmt.Sprintf(format, args...))
}

func (o *leftOutcome) failed(condition string) bool { return len(o.failures[condition]) > 0 }

func (o *leftOutcome) failure(condition string) string {
	return strings.Join(o.failures[condition], "; ")
}

func (o *leftOutcome) summary() string {
	var parts []string
	for _, condition := range leftConditions {
		switch {
		case o.failed(condition):
			parts = append(parts, condition+"=fail")
		case o.checked[condition]:
			parts = append(parts, condition+"=pass")
		}
	}
	return strings.Join(parts, " ")
}

const insideRead = testMark + "SELECT pg_catalog.current_setting('application_name'), pg_catalog.current_setting('transaction_isolation'), " +
	"pg_catalog.pg_backend_pid()"

type packageClient struct{ c *Conn }

func (p packageClient) written(ctx context.Context, path string) (time.Time, bool, error) {
	return Written(ctx, p.c, path)
}

func (p packageClient) findByID(ctx context.Context, id string) (path string, found, unlisted bool, err error) {
	return FindByID(ctx, p.c, id)
}

func (p packageClient) read(ctx context.Context, path string) ([]byte, bool, error) {
	return Read(ctx, p.c, path)
}

func (p packageClient) createTables(ctx context.Context) error { return CreateTables(ctx, p.c) }

func (p packageClient) importSession(ctx context.Context, path string, content []byte, mtime time.Time) (Outcome, error) {
	return Import(ctx, p.c, path, content, mtime)
}

func (p packageClient) appendTo(ctx context.Context, path string, saved int64, content []byte, mtime time.Time) error {
	return Append(ctx, p.c, path, saved, content, mtime)
}

func (p packageClient) replace(ctx context.Context, path string, saved int64, content []byte, mtime time.Time) error {
	return Replace(ctx, p.c, path, saved, content, mtime)
}

func (p packageClient) inside(ctx context.Context) (app, isolation string, pid uint32, err error) {
	var backend int32
	err = inTransaction(ctx, p.c, true, func(pin pinned) error {
		return pin.queryRow(ctx, insideRead).Scan(&app, &isolation, &backend)
	})
	return app, isolation, uint32(backend), err
}

func (p packageClient) conn() *pgx.Conn { return raw(p.c) }

func pauseInNextTransaction() func(sql string) {
	opened, paused := false, false
	return func(sql string) {
		switch {
		case paused:
		case opened:
			paused = true
			time.Sleep(leftPause)
		case isOpening(sql):
			opened = true
		}
	}
}

const (
	firstWritten  = "Written with the tables missing"
	firstBegin    = "the BEGIN of Written with the tables missing"
	firstRollback = "the ROLLBACK after Written with the tables missing"
)

func pauseBeforeRollback() func(sql string) {
	paused := false
	return func(sql string) {
		if !paused && strings.EqualFold(sql, "rollback") {
			paused = true
			time.Sleep(leftPause)
		}
	}
}

type ended struct {
	sent bool
	err  error
}

func transactionEnds(trace *tracer) func() (begin, rollback ended) {
	var begin, rollback ended
	trace.hookEnd(func(sql string, err error) {
		switch {
		case !begin.sent && isOpening(sql):
			begin = ended{sent: true, err: err}
		case !rollback.sent && strings.EqualFold(sql, "rollback"):
			rollback = ended{sent: true, err: err}
		}
	})
	return func() (ended, ended) {
		trace.hookEnd(nil)
		return begin, rollback
	}
}

func movedOnRefusal(sent []sentTo, connects int) bool {
	moved := slices.IndexFunc(sent, func(s sentTo) bool { return s.conn > 0 })
	if connects != 1 || moved < 1 {
		return false
	}
	refused, retried := sent[moved-1], sent[moved]
	return refused.conn == 0 && retried.conn == 1 && isOpening(refused.sql) &&
		sqlstate(refused.err) == "57014" && retried.sql == refused.sql && retried.err == nil
}

func acceptsMove(entry string, sent []sentTo, connects int) bool {
	return entry == "statement_timeout" && movedOnRefusal(sent, connects)
}

func firstOpeningFails(entry string, begin error, sent []sentTo, connects int) bool {
	return begin != nil && !(sqlstate(begin) == "57014" && acceptsMove(entry, sent, connects))
}

const statementTimeoutSource = "(SELECT source FROM pg_catalog.pg_settings WHERE name = 'statement_timeout')"

func backendReads(ctx context.Context, conn *pgx.Conn, probe string) (uint32, string, error) {
	if probe == "" {
		probe = "''"
	}
	var pid int32
	var value string
	err := ownRead(func() error {
		return conn.QueryRow(ctx, testMark+"SELECT pg_catalog.pg_backend_pid(), "+probe, pgx.QueryExecModeExec).Scan(&pid, &value)
	})
	return uint32(pid), value, err
}

func ownRead(read func() error) error {
	for start := time.Now(); ; {
		err := read()
		if sqlstate(err) != "57014" || time.Since(start) >= leftBound {
			return err
		}
	}
}

func sqlstate(err error) string {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return pgErr.Code
	}
	return ""
}

func stored(ctx context.Context, admin *pgx.Conn, path string) string {
	var content string
	var byteLen, mtime int64
	row := ""
	switch err := admin.QueryRow(ctx, "SELECT content, byte_len, mtime_ms FROM public.omp_session_files WHERE path = $1", path).Scan(&content, &byteLen, &mtime); {
	case errors.Is(err, pgx.ErrNoRows):
		row = "no row"
	case err != nil:
		return fmt.Sprintf("a row the admin cannot read (%v)", err)
	default:
		row = fmt.Sprintf("content %q, byte_len %d, mtime_ms %d", content, byteLen, mtime)
	}
	rows, err := admin.Query(ctx, "SELECT start_offset, content FROM public.omp_session_files_parts WHERE path = $1 ORDER BY start_offset", path)
	if err != nil {
		return fmt.Sprintf("%s, parts the admin cannot read (%v)", row, err)
	}
	parts, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (string, error) {
		var offset int64
		var part string
		err := row.Scan(&offset, &part)
		return fmt.Sprintf("%d:%q", offset, part), err
	})
	if err != nil {
		return fmt.Sprintf("%s, parts the admin cannot read (%v)", row, err)
	}
	return fmt.Sprintf("%s, parts [%s]", row, strings.Join(parts, " "))
}

func storedRow(content string, byteLen int, mtime time.Time, parts ...[2]string) string {
	shown := make([]string, len(parts))
	for i, part := range parts {
		shown[i] = fmt.Sprintf("%s:%q", part[0], part[1])
	}
	return fmt.Sprintf("content %q, byte_len %d, mtime_ms %d, parts [%s]", content, byteLen, mtime.UnixMilli(), strings.Join(shown, " "))
}

func storedKeys(ctx context.Context, admin *pgx.Conn, path string) string {
	var id string
	var references []string
	if err := admin.QueryRow(ctx, "SELECT coalesce((SELECT session_id FROM public.omp_session_files_ids WHERE path = $1), 'none'), "+
		"ARRAY(SELECT sha256 FROM public.omp_session_files_refs WHERE path = $1 ORDER BY sha256)", path).Scan(&id, &references); err != nil {
		return fmt.Sprintf("keys the admin cannot read (%v)", err)
	}
	return fmt.Sprintf("id %s, references %q", id, references)
}

const noRow = "no row, parts []"

func temporaryFailure(ctx context.Context, conn *pgx.Conn) string {
	var names []string
	if err := ownRead(func() error {
		rows, err := conn.Query(ctx, testMark+"SELECT c.relname::text FROM pg_catalog.pg_class c "+
			"WHERE c.relnamespace = pg_catalog.pg_my_temp_schema() AND c.relkind = 'r' ORDER BY c.relname", pgx.QueryExecModeExec)
		if err != nil {
			return err
		}
		names, err = pgx.CollectRows(rows, pgx.RowTo[string])
		return err
	}); err != nil {
		return fmt.Sprintf("list the backend's temporary tables: %v", err)
	}
	var failures []string
	for _, name := range names {
		var held int64
		if err := ownRead(func() error {
			return conn.QueryRow(ctx, testMark+"SELECT count(*) FROM pg_temp."+pgx.Identifier{name}.Sanitize(), pgx.QueryExecModeExec).Scan(&held)
		}); err != nil {
			failures = append(failures, fmt.Sprintf("count the rows of pg_temp.%s: %v", name, err))
		} else if held != 0 {
			failures = append(failures, fmt.Sprintf("the temporary table %s holds %d rows, want none: a statement of the client wrote it", name, held))
		}
	}
	return strings.Join(failures, "; ")
}

type leftRun struct {
	name                             string
	pooled                           bool
	shard                            int
	server                           leftServer
	noRights                         string
	admin, watcher, adminRO, console *pgx.Conn
	sessions                         int
	pids                             map[uint32]bool
	openings                         int
	cases, failed, skipped           int
	entries, fixed                   int
	statements, other                int
	postgres, pgbouncer              string
}

func (r *leftRun) start(t *testing.T, fixture postgresFixture) (has, timed map[string]bool) {
	t.Helper()
	r.server = startLeftServers(t, fixture)[0]
	if r.pooled {
		startLeftPool(t, &r.server)
	}
	r.noRights, r.pids = noRightsRole(t), map[uint32]bool{}
	r.admin, r.watcher, r.adminRO = connectFor(t, r.server.admin), connectFor(t, r.server.admin), connectFor(t, r.server.adminRO)
	maintenance := connectFor(t, r.server.maintenance)
	r.postgres = postgresVersion(t, maintenance)
	if r.pooled {
		r.console = connectFor(t, r.server.console)
		r.pgbouncer = pgBouncerVersion(t, r.console)
	}
	return userSettings(t, maintenance)
}

func connectFor(t *testing.T, address string) *pgx.Conn {
	t.Helper()
	conn, err := pgx.Connect(context.Background(), address)
	if err != nil {
		t.Fatalf("connect for the test's own statements: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}

func (r *leftRun) session() (path, id string) {
	r.sessions++
	return leftSession(r.sessions)
}

func (r *leftRun) record(sent []sentTo, backends ...uint32) {
	r.openings += len(openings(sent))
	if !r.pooled {
		for _, s := range sent {
			r.pids[s.pid] = true
		}
	}
	for _, pid := range backends {
		if pid != 0 {
			r.pids[pid] = true
		}
	}
}

func (r *leftRun) gone(t *testing.T, pids ...uint32) bool {
	t.Helper()
	return testwait.Holds(leftBound, 20*time.Millisecond, func() bool {
		for _, pid := range pids {
			if alive(t, r.watcher, pid) {
				return false
			}
		}
		return true
	})
}

func (r *leftRun) onBackend(t *testing.T, client packageClient, address string, read func(*pgx.Conn)) {
	t.Helper()
	if !r.pooled {
		read(client.conn())
		return
	}
	ctx := context.Background()
	further, err := pgx.Connect(ctx, address)
	if err != nil {
		t.Fatalf("connect a further client of the pool: %v", err)
	}
	defer func() { _ = further.Close(ctx) }()
	read(further)
}

func (r *leftRun) operate(t *testing.T, client packageClient, trace *tracer, o *leftOutcome, timed bool) (inside, waited uint32, begin ended) {
	t.Helper()
	ctx := context.Background()
	path, id := r.session()
	first := leftFirst(id)
	refused := strings.TrimSuffix(path, ".jsonl") + "-nul.jsonl"
	if _, err := r.admin.Exec(ctx, "DROP TABLE IF EXISTS public.omp_session_files, public.omp_session_files_parts, "+
		"public.omp_session_files_ids, public.omp_session_files_refs, public.omp_session_files_blobs"); err != nil {
		t.Fatalf("drop the tables: %v", err)
	}
	if timed {
		pauses := []func(string){pauseInNextTransaction(), pauseBeforeRollback()}
		trace.hook(func(_ *pgx.Conn, sql string) {
			for _, wait := range pauses {
				wait(sql)
			}
		})
	}
	ends := transactionEnds(trace)
	at, found, err := client.written(ctx, path)
	trace.hook(nil)
	began, rolledBack := ends()
	begin = began
	if err != nil || found {
		o.fail(condOperations, "%s = %v, %t, %v; want no session", firstWritten, at, found, err)
	}
	if rolledBack.sent && rolledBack.err != nil {
		o.fail(condOperations, "%s = %v; want the server to take it", firstRollback, rolledBack.err)
	}
	if err := client.createTables(ctx); err != nil {
		o.fail(condOperations, "CreateTables = %v", err)
	}
	for _, statement := range slices.Concat(idTable, refTables, []string{grantKeyTables(r.server.names.client)}) {
		if _, err := r.admin.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	putBlobs(t, r.admin, leftBlob)
	if outcome, err := client.importSession(ctx, path, first, leftFirstAt); err != nil || outcome != Copied {
		o.fail(condOperations, "Import = %q, %v; want %q", outcome, err, Copied)
	}
	if got, want := stored(ctx, r.admin, path), storedRow(string(first), len(first), leftFirstAt); got != want {
		o.fail(condData, "after Import the tables hold %s; want %s", got, want)
	}
	if got, want := storedKeys(ctx, r.admin, path), fmt.Sprintf("id %s, references %q", id, []string{leftBlob}); got != want {
		o.fail(condData, "after Import the tables hold %s; want %s", got, want)
	}
	if at, found, err := client.written(ctx, path); err != nil || !found || !at.Equal(leftFirstAt) {
		o.fail(condOperations, "Written = %v, %t, %v; want the session at %v", at, found, err, leftFirstAt)
	}
	if got, found, unlisted, err := client.findByID(ctx, id); err != nil || !found || unlisted || got != path {
		o.fail(condOperations, "FindByID(%q) = %q, %t, unlisted %t, %v; want %q through its id row", id, got, found, unlisted, err, path)
	}
	content, found, err := client.read(ctx, path)
	if err != nil || !found || !bytes.Equal(content, first) {
		o.fail(condOperations, "Read = %q, %t, %v; want %q", content, found, err, first)
	}
	if _, err := client.importSession(ctx, refused, leftNUL, leftFirstAt); err == nil ||
		!strings.Contains(err.Error(), "invalid byte sequence") {
		o.fail(condOperations, "Import of content with a NUL byte = %v; want it refused as an invalid byte sequence", err)
	}
	if got := stored(ctx, r.admin, refused); got != noRow {
		o.fail(condData, "after the refused Import the tables hold %s at its path; want nothing", got)
	}

	app, isolation, inside, err := client.inside(ctx)
	switch {
	case err != nil:
		o.fail(condApp, "the read inside the client's transaction failed: %v", err)
		o.fail(condIsolation, "the read inside the client's transaction failed: %v", err)
	default:
		if app != clientName {
			o.fail(condApp, "inside the client's transaction application_name reads %q, want %q", app, clientName)
		}
		if isolation != "read committed" {
			o.fail(condIsolation, "inside the client's transaction transaction_isolation reads %q, want read committed", isolation)
		}
	}
	waited, shown, err := r.heldAppend(ctx, client, path, int64(len(first)), o, timed)
	if err != nil {
		o.fail(condApp, "pg_stat_activity never showed a backend waiting for the row the admin held (%v)", err)
	} else if shown != clientName {
		o.fail(condApp, "while it waited for the row, pg_stat_activity showed backend %d's application_name as %q, want %q", waited, shown, clientName)
	}
	saved := int64(len(first))
	if got, want := stored(ctx, r.admin, path), storedRow(string(first), len(first)+len(leftAppended), leftAppendedAt,
		[2]string{strconv.Itoa(len(first)), string(leftAppended)}); got != want {
		o.fail(condData, "after Append the tables hold %s; want %s", got, want)
	}
	saved += int64(len(leftAppended))
	if err := client.replace(ctx, path, saved, leftReplaced, leftReplacedAt); err != nil {
		o.fail(condOperations, "Replace = %v", err)
	}
	if got, want := stored(ctx, r.admin, path), storedRow("", len(leftReplaced), leftReplacedAt, [2]string{"0", string(leftReplaced)}); got != want {
		o.fail(condData, "after Replace the tables hold %s; want %s", got, want)
	}
	if got, want := storedKeys(ctx, r.admin, path), fmt.Sprintf("id left, references %q", []string{}); got != want {
		o.fail(condData, "after Replace the tables hold %s; want %s", got, want)
	}
	if content, found, err := client.read(ctx, path); err != nil || !found || !bytes.Equal(content, leftReplaced) {
		o.fail(condOperations, "Read after Replace = %q, %t, %v; want %q", content, found, err, leftReplaced)
	}
	return inside, waited, begin
}

func (r *leftRun) heldAppend(ctx context.Context, client packageClient, path string, saved int64, o *leftOutcome, timed bool) (uint32, string, error) {
	lock, err := r.admin.Begin(ctx)
	if err != nil {
		return 0, "", err
	}
	holder := r.admin.PgConn().PID()
	var one int
	if err := lock.QueryRow(ctx, "SELECT 1 FROM public.omp_session_files WHERE path = $1 FOR UPDATE", path).Scan(&one); err != nil {
		_ = lock.Rollback(ctx)
		if err := client.appendTo(ctx, path, saved, leftAppended, leftAppendedAt); err != nil {
			o.fail(condOperations, "Append = %v", err)
		}
		return 0, "", fmt.Errorf("hold the session's row: %w", err)
	}
	done := make(chan error, 1)
	go func() { done <- client.appendTo(ctx, path, saved, leftAppended, leftAppendedAt) }()
	var appended, unseen, read error
	returned, seen, shown, waited := false, false, "", uint32(0)
	for watching := time.Now(); !seen && !returned; {
		if time.Since(watching) >= leftBound {
			unseen = fmt.Errorf("the Append did not wait for the row within %s (the watcher's last read: %v)", leftBound, read)
			break
		}
		var pid int32
		var name string
		read = r.watcher.QueryRow(ctx, "SELECT pid, application_name FROM pg_catalog.pg_stat_activity WHERE "+lockwaittest.Waiting+
			" AND $1 = ANY (pg_catalog.pg_blocking_pids(pid))", int64(holder)).Scan(&pid, &name)
		if read == nil {
			seen, shown, waited = true, name, uint32(pid)
			continue
		}
		select {
		case appended = <-done:
			returned = true
			unseen = errors.New("the Append returned before the watcher saw it wait for the row")
		case <-time.After(5 * time.Millisecond):
		}
	}
	if seen && timed {
		holding := time.Now()
		returned = testwait.Holds(leftRowHold, 5*time.Millisecond, func() bool {
			if !returned {
				select {
				case appended = <-done:
					returned = true
				default:
				}
			}
			// An early Append failure must not shorten the row's timed hold.
			return returned && time.Since(holding) >= leftRowHold
		})
	}
	if err := lock.Commit(ctx); err != nil {
		_ = lock.Rollback(ctx)
		return waited, shown, fmt.Errorf("release the session's row: %w", err)
	}
	if !returned {
		select {
		case appended = <-done:
		case <-time.After(leftBound):
			appended = fmt.Errorf("Append did not return within %s of the row's release", leftBound)
		}
	}
	if appended != nil {
		o.fail(condOperations, "Append while the admin held the row = %v", appended)
	}
	return waited, shown, unseen
}

func (r *leftRun) entryCase(t *testing.T, c leftCase) *leftOutcome {
	t.Helper()
	ctx := context.Background()
	o := newLeftOutcome(condOperations, condData, condTemp, condApp, condIsolation)
	trace := &tracer{}
	var conn *Conn
	var left uint32
	var leftValue string
	var err error
	if r.pooled {
		leaving, err := pgx.Connect(ctx, r.server.pooled)
		if err != nil {
			t.Fatalf("connect the client that leaves %s: %v", c.name, err)
		}
		left, leftValue, err = leaveOn(ctx, leaving, c)
		_ = leaving.Close(ctx)
		if err != nil {
			t.Fatal(err)
		}
		conn = tracedConn(t, r.server.pooled, trace)
	} else {
		address := r.server.client
		if c.superuser {
			address = r.server.admin
		}
		conn = tracedConn(t, address, trace)
		if left, leftValue, err = leaveOn(ctx, raw(conn), c); err != nil {
			t.Fatal(err)
		}
	}
	client := packageClient{conn}
	trace.take()
	inside, waited, begin := r.operate(t, client, trace, o, c.timed)

	var after uint32
	var value, source string
	var read error
	r.onBackend(t, client, r.server.pooled, func(backend *pgx.Conn) {
		if failure := temporaryFailure(ctx, backend); failure != "" {
			o.fail(condTemp, "%s", failure)
		}
		if c.unrepairable {
			after, _, _ = backendReads(ctx, backend, "")
			return
		}
		after, value, read = backendReads(ctx, backend, c.probe)
		if read == nil && c.entry == "statement_timeout" {
			_, source, read = backendReads(ctx, backend, statementTimeoutSource)
		}
	})
	sent, connects := trace.take()
	r.record(sent, left, inside, after)
	moved := acceptsMove(c.entry, sent, connects)
	if firstOpeningFails(c.entry, begin.err, sent, connects) {
		o.fail(condOperations, "%s = %v; want the server to take it", firstBegin, begin.err)
	}
	if watched := cmp.Or(inside, left); waited != 0 && waited != watched && !(moved && waited == after) {
		o.fail(condApp, "the backend pg_stat_activity showed waiting for the row the admin held is %d, want %d, the client's", waited, watched)
	}
	if !c.unrepairable {
		o.checked[condPID] = true
		switch {
		case read != nil:
			o.fail(condPID, "the read on the client's backend after the case failed: %v", read)
		case after != left && !moved:
			o.fail(condPID, "after the case the client's server connection is backend %d, want %d, the one the entry was left on", after, left)
		case after != left && !r.gone(t, left):
			o.fail(condPID, "backend %d, which the client left when the server refused its opening, is still in pg_stat_activity %s after the case",
				left, leftBound)
		case after != left && source == "session":
			o.fail(condPID, "after the case backend %d, the connection the client moved to, holds a statement_timeout of its session's own, %q",
				after, value)
		case after != left:
		case value != leftValue:
			o.fail(condPID, "after the case backend %d reads the entry as %q, want %q, the value left on it", after, value, leftValue)
		case !r.pooled && c.entry == "application_name" && value != "left":
			o.fail(condPID, "after the case the backend's own application_name reads %q, want left", value)
		}
	}
	if c.unrepairable {
		o.checked[condClosed] = true
		now := cmp.Or(inside, after)
		if !r.pooled {
			now = client.conn().PgConn().PID()
		}
		switch {
		case connects == 0:
			o.fail(condClosed, "the client opened no new connection, want one in place of backend %d, which it cannot repair", left)
		case now == left:
			o.fail(condClosed, "the client's transactions still run on backend %d, which it cannot repair", left)
		case !r.gone(t, left):
			o.fail(condClosed, "backend %d, which the client cannot repair, is still in pg_stat_activity %s after the case", left, leftBound)
		}
	}
	return o
}

func leaveOn(ctx context.Context, conn *pgx.Conn, c leftCase) (uint32, string, error) {
	if _, err := conn.Exec(ctx, testMark+c.left); err != nil {
		return 0, "", fmt.Errorf("leave %s with %s: %w", c.name, c.left, err)
	}
	pid, value, err := backendReads(ctx, conn, c.probe)
	if err != nil {
		return 0, "", fmt.Errorf("read %s back after leaving it: %w", c.name, err)
	}
	return pid, value, nil
}

func (r *leftRun) fourInARow(t *testing.T) *leftOutcome {
	t.Helper()
	ctx := context.Background()
	o := newLeftOutcome(condOperations, condClosed)
	trace := &tracer{}
	conn := tracedConn(t, r.server.lockedOut, trace)
	trace.take()
	path, _ := r.session()
	at, found, err := Written(ctx, conn, path)
	sent, connects := trace.take()
	pids := openings(sent)
	r.record(sent)
	if err == nil || !strings.Contains(err.Error(), "SQLSTATE 42501") || !strings.Contains(err.Error(), fmt.Sprintf("%d tries", pg.SessionStoreTries)) {
		o.fail(condOperations, "Written as a login locked out of every table = %v, %t, %v; want it to fail after %d tries naming SQLSTATE 42501",
			at, found, err, pg.SessionStoreTries)
	}
	if connects != pg.SessionStoreTries-1 || len(pids) != pg.SessionStoreTries || !distinct(pids) {
		o.fail(condClosed, "the client opened %d new connections and its transaction on backends %v; want %d opened and %d distinct backends",
			connects, pids, pg.SessionStoreTries-1, pg.SessionStoreTries)
	}
	if !r.gone(t, pids...) {
		o.fail(condClosed, "the backends %v the client closed are not all gone from pg_stat_activity", pids)
	}
	if !conn.IsClosed() {
		o.fail(condClosed, "after the fourth failure the Conn is open, want its connection closed")
	}
	return o
}

func (r *leftRun) poolOfFour(t *testing.T) *leftOutcome {
	t.Helper()
	ctx := context.Background()
	o := newLeftOutcome(condOperations, condData, condClosed)
	for _, statement := range createTables {
		if _, err := r.admin.Exec(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	held := make([]*pgx.Conn, 4)
	pids := make([]uint32, len(held))
	for i := range held {
		conn, err := pgx.Connect(ctx, r.server.pooled4)
		if err != nil {
			t.Fatalf("connect client %d of the pool of four: %v", i+1, err)
		}
		defer func() { _ = conn.Close(ctx) }()
		held[i] = conn
		if _, err := conn.Exec(ctx, testMark+"BEGIN"); err != nil {
			t.Fatal(err)
		}
		if pids[i], _, err = backendReads(ctx, conn, ""); err != nil {
			t.Fatal(err)
		}
		if i > 0 {
			if _, err := conn.Exec(ctx, testMark+"SET SESSION AUTHORIZATION "+r.noRights); err != nil {
				t.Fatal(err)
			}
		}
	}
	if !distinct(pids) {
		t.Fatalf("the four clients of the pool of four in BEGIN hold backends %v, want four server connections", pids)
	}
	for _, conn := range held {
		if _, err := conn.Exec(ctx, testMark+"COMMIT"); err != nil {
			t.Fatal(err)
		}
		_ = conn.Close(ctx)
	}
	trace := &tracer{}
	conn := tracedConn(t, r.server.pooled4, trace)
	trace.take()
	path, _ := r.session()
	if err := Replace(ctx, conn, path, Absent, leftReplaced, leftReplacedAt); err != nil {
		o.fail(condOperations, "Replace through a pool of four with three server connections it cannot repair = %v", err)
	}
	_, _, now, err := packageClient{conn}.inside(ctx)
	sent, connects := trace.take()
	r.record(sent, append(slices.Clone(pids), now)...)
	if err != nil || now != pids[0] {
		o.fail(condClosed, "after the write the client's server connection is backend %d (%v), want %d, the clean one", now, err, pids[0])
	}
	if connects != 3 {
		o.fail(condClosed, "the write opened %d new connections, want exactly 3: one in place of each server connection left under "+
			"SET SESSION AUTHORIZATION %s, which PgBouncer hands out before the clean one", connects, r.noRights)
	}
	if !r.gone(t, pids[1:]...) {
		o.fail(condClosed, "the backends %v the client closed are not all gone from pg_stat_activity", pids[1:])
	}
	if got, want := stored(ctx, r.admin, path), storedRow("", len(leftReplaced), leftReplacedAt, [2]string{"0", string(leftReplaced)}); got != want {
		o.fail(condData, "after the write the tables hold %s; want %s", got, want)
	}
	return o
}

func (r *leftRun) readOnlyDefault(t *testing.T) *leftOutcome {
	t.Helper()
	ctx := context.Background()
	o := newLeftOutcome(condOperations, condData, condPID)
	address := r.server.clientRO
	if r.pooled {
		address = r.server.pooledRO
	}
	trace := &tracer{}
	conn := tracedConn(t, address, trace)
	client := packageClient{conn}
	trace.take()
	_, _, before, err := client.inside(ctx)
	if err != nil {
		t.Fatalf("read the client's backend: %v", err)
	}
	path, id := r.session()
	refused := func(what string, err error) {
		var refusal *ReadOnlyDefaultError
		if !errors.As(err, &refusal) {
			o.fail(condOperations, "%s under the database's read-only default = %v; want *ReadOnlyDefaultError", what, err)
		}
	}
	refused("CreateTables", client.createTables(ctx))
	_, err = client.importSession(ctx, path, leftFirst(id), leftFirstAt)
	refused("Import", err)
	refused("Append", client.appendTo(ctx, readOnlySession, int64(len(readOnlyContent)), leftAppended, leftAppendedAt))
	refused("Replace", client.replace(ctx, readOnlySession, int64(len(readOnlyContent)), leftReplaced, leftReplacedAt))
	if at, found, err := client.written(ctx, readOnlySession); err != nil || !found || at.UnixMilli() != readOnlyAt {
		o.fail(condOperations, "Written under the read-only default = %v, %t, %v; want the session at %d", at, found, err, readOnlyAt)
	}
	if got, found, unlisted, err := client.findByID(ctx, readOnlyID); err != nil || !found || unlisted || got != readOnlySession {
		o.fail(condOperations, "FindByID under the read-only default = %q, %t, unlisted %t, %v; want %q through its id row",
			got, found, unlisted, err, readOnlySession)
	}
	if content, found, err := client.read(ctx, readOnlySession); err != nil || !found || string(content) != readOnlyContent {
		o.fail(condOperations, "Read under the read-only default = %q, %t, %v; want %q", content, found, err, readOnlyContent)
	}
	var rows, parts int
	if err := r.adminRO.QueryRow(ctx, "SELECT (SELECT count(*) FROM public.omp_session_files), (SELECT count(*) FROM public.omp_session_files_parts)").
		Scan(&rows, &parts); err != nil || rows != 1 || parts != 0 {
		o.fail(condData, "the read-only database's tables hold %d rows and %d parts (%v); want its one row and no part", rows, parts, err)
	}
	if got, want := stored(ctx, r.adminRO, readOnlySession), storedRow(readOnlyContent, len(readOnlyContent), time.UnixMilli(readOnlyAt)); got != want {
		o.fail(condData, "the read-only database holds %s; want %s", got, want)
	}
	_, _, after, err := client.inside(ctx)
	sent, connects := trace.take()
	r.record(sent, before, after)
	if err != nil || after != before || connects != 0 || !alive(t, r.watcher, before) {
		o.fail(condPID, "after the writes the client runs on backend %d (%v) and opened %d connections; want backend %d, still in "+
			"pg_stat_activity, and none opened: the refusal keeps its connection", after, err, connects, before)
	}
	return o
}

type leftFixed struct {
	name   string
	run    func(t *testing.T) *leftOutcome
	renews bool
}

const (
	unrepairableCase = "an unrepairable server connection"
	readOnlyCase     = "the database's read-only default"
)

func (r *leftRun) unrepairable() leftCase {
	return leftCase{name: unrepairableCase, left: "SET SESSION AUTHORIZATION " + r.noRights, superuser: true, unrepairable: true}
}

func (r *leftRun) fixedCases() []leftFixed {
	empty := leftCase{name: "an empty search_path", entry: "search_path", left: "SET search_path = ''", probe: "pg_catalog.current_setting('search_path')"}
	cases := []leftFixed{
		{name: empty.name, run: func(t *testing.T) *leftOutcome { return r.entryCase(t, empty) }, renews: true},
		{name: unrepairableCase, run: func(t *testing.T) *leftOutcome { return r.entryCase(t, r.unrepairable()) }, renews: true},
	}
	if r.pooled {
		cases = append(cases, leftFixed{name: "a pool of four server connections, three unrepairable", run: r.poolOfFour})
	} else {
		cases = append(cases, leftFixed{name: "four unrepairable server connections in a row", run: r.fourInARow})
	}
	return append(cases, leftFixed{name: readOnlyCase, run: r.readOnlyDefault})
}

func (r *leftRun) subtest(t *testing.T, name string, run func(t *testing.T) *leftOutcome) {
	t.Run(name, func(t *testing.T) {
		r.cases++
		defer func() {
			if t.Failed() {
				r.failed++
			}
			if t.Skipped() {
				r.skipped++
			}
		}()
		o := run(t)
		t.Logf("left-setting case %s %q: %s", r.name, name, o.summary())
		for _, condition := range leftConditions {
			if failure := o.failure(condition); failure != "" {
				t.Errorf("%s: %s", condition, failure)
			}
		}
	})
}

func (r *leftRun) renew(t *testing.T) string {
	t.Helper()
	ctx := context.Background()
	before, err := pgx.Connect(ctx, r.server.pooled)
	if err != nil {
		return fmt.Sprintf("connect the client of the pool that reads its server connection before RECONNECT: %v", err)
	}
	old, _, err := backendReads(ctx, before, "")
	_ = before.Close(ctx)
	if err != nil {
		return fmt.Sprintf("read the pool's server connection before RECONNECT: %v", err)
	}
	after, err := pgx.Connect(ctx, r.server.pooled)
	if err != nil {
		return fmt.Sprintf("connect the client of the pool that reads its server connection after RECONNECT: %v", err)
	}
	defer func() { _ = after.Close(ctx) }()
	if _, err := r.console.Exec(ctx, "RECONNECT "+poolSet); err != nil {
		return fmt.Sprintf("RECONNECT %s on PgBouncer's admin console: %v", poolSet, err)
	}
	renewed, _, err := backendReads(ctx, after, "")
	switch {
	case err != nil:
		return fmt.Sprintf("read the pool's server connection after RECONNECT: %v", err)
	case renewed == old:
		return fmt.Sprintf("after RECONNECT a client of the pool still reaches backend %d, which holds what the case before left", old)
	case !r.gone(t, old):
		return fmt.Sprintf("after RECONNECT backend %d, which holds what the case before left, is still in pg_stat_activity", old)
	}
	return ""
}

func (r *leftRun) run(t *testing.T, cases []leftCase, fixed []leftFixed) {
	t.Helper()
	after := func(renews bool) {
		if !r.pooled || !renews {
			return
		}
		if failure := r.renew(t); failure != "" {
			t.Fatalf("the pool's server connection cannot be renewed, so the next case would run on what the last left: %s", failure)
		}
	}
	for _, c := range cases {
		r.subtest(t, c.name, func(t *testing.T) *leftOutcome { return r.entryCase(t, c) })
		after(true)
	}
	for _, f := range fixed {
		r.subtest(t, f.name, f.run)
		after(f.renews)
	}
	r.holdLog(t)
}

func (r *leftRun) holdLog(t *testing.T) {
	t.Helper()
	jsonlog := r.markedLog(t)
	statements, recognized, other, problems := clientStatementsInLog(jsonlog, r.pids)
	r.statements, r.other = statements, len(other)
	t.Logf("left-setting %s log rule: %d statements of the client on %d backends, %d under another name, %d problems",
		r.name, statements, len(r.pids), len(other), len(problems))
	t.Logf("left-setting %s recognized openings by backend: %v; sent %d", r.name, recognized, r.openings)
	for _, entry := range slices.Concat(other, problems)[:min(20, len(other)+len(problems))] {
		t.Errorf("the server's log: %s", entry)
	}
	if failure := holdOpenings(recognized, r.openings); failure != "" {
		t.Errorf("%s: %s", r.name, failure)
	}
}

func (r *leftRun) markedLog(t *testing.T) []byte {
	t.Helper()
	mark := fmt.Sprintf("left-setting log mark %s %d", r.name, time.Now().UnixNano())
	if _, err := r.watcher.Exec(context.Background(), "SELECT '"+mark+"'"); err != nil {
		t.Fatalf("write the log's mark: %v", err)
	}
	var jsonlog []byte
	if !testwait.Holds(leftBound, 100*time.Millisecond, func() bool {
		var err error
		jsonlog, err = os.ReadFile(r.server.log)
		return err == nil && bytes.Contains(jsonlog, []byte(mark))
	}) {
		t.Fatalf("the server's log %s holds no line of %q after %s", r.server.log, mark, leftBound)
	}
	return jsonlog
}

var pgBouncerAnswer = regexp.MustCompile(`\APgBouncer ([0-9]+)\.([0-9]+)\.([0-9]+)\z`)

func pgBouncerVersion(t *testing.T, console *pgx.Conn) string {
	t.Helper()
	var answer string
	if err := console.QueryRow(context.Background(), "SHOW VERSION", pgx.QueryExecModeSimpleProtocol).Scan(&answer); err != nil {
		t.Fatalf("SHOW VERSION on PgBouncer's admin console: %v", err)
	}
	match := pgBouncerAnswer.FindStringSubmatch(answer)
	if match == nil {
		t.Fatalf("PgBouncer's admin console answered SHOW VERSION with %q, which does not read PgBouncer <major>.<minor>.<patch>", answer)
	}
	major, _ := strconv.Atoi(match[1])
	minor, _ := strconv.Atoi(match[2])
	if major > 1 || major == 1 && minor >= 26 {
		t.Fatalf("PgBouncer %s.%s.%s is 1.26.0 or later, which resets default_transaction_read_only for each client and so hides "+
			"the fault the read-only cases are for: run the test with a PgBouncer before 1.26.0 (LEGION_TEST_PGBOUNCER)", match[1], match[2], match[3])
	}
	return match[1] + "." + match[2] + "." + match[3]
}

func postgresVersion(t *testing.T, conn *pgx.Conn) string {
	t.Helper()
	var version string
	var number int
	if err := conn.QueryRow(context.Background(), "SELECT current_setting('server_version'), current_setting('server_version_num')::int").
		Scan(&version, &number); err != nil {
		t.Fatal(err)
	}
	if number < 160004 {
		t.Fatalf("the server is PostgreSQL %s, older than 16.4, the first 16 release with restrict_nonsystem_relation_kind", version)
	}
	return strings.Fields(version)[0]
}

func TestTheClientHoldsUnderEveryLeftSetting(t *testing.T) {
	t.Parallel()
	for _, fixture := range []postgresFixture{postgres16, postgres18} {
		t.Run(fixture.version, func(t *testing.T) {
			t.Parallel()
			runLeftSettings(t, fixture)
		})
	}
}

func runLeftSettings(t *testing.T, fixture postgresFixture) {
	var runs []*leftRun
	for _, pooled := range []bool{false, true} {
		for shard := range leftShards {
			name := "direct"
			if pooled {
				name = "pooled"
			}
			runs = append(runs, &leftRun{name: fmt.Sprintf("%s-%d", name, shard+1), pooled: pooled, shard: shard})
		}
	}
	t.Cleanup(func() {
		var direct, pooled leftRun
		for _, r := range runs {
			if want := r.entries + r.fixed; r.cases != want {
				t.Errorf("the %s run ran %d cases, want %d: %d entries the server has and %d fixed cases", r.name, r.cases, want, r.entries, r.fixed)
			}
			total := &direct
			if r.pooled {
				total = &pooled
			}
			total.cases, total.failed, total.skipped = total.cases+r.cases, total.failed+r.failed, total.skipped+r.skipped
			total.statements, total.other = total.statements+r.statements, total.other+r.other
			total.postgres, total.pgbouncer = cmp.Or(total.postgres, r.postgres), cmp.Or(total.pgbouncer, r.pgbouncer)
		}
		t.Logf("left-setting summary postgresql=%s pgbouncer=%s direct cases=%d failed=%d skipped=%d statements=%d other-name=%d "+
			"pooled cases=%d failed=%d skipped=%d statements=%d other-name=%d", cmp.Or(direct.postgres, pooled.postgres), pooled.pgbouncer,
			direct.cases, direct.failed, direct.skipped, direct.statements, direct.other,
			pooled.cases, pooled.failed, pooled.skipped, pooled.statements, pooled.other)
	})
	for _, kind := range []string{"direct", "pooled"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			var shards sync.WaitGroup
			for _, r := range runs {
				if r.pooled != (kind == "pooled") {
					continue
				}
				shards.Go(func() {
					t.Run(strconv.Itoa(r.shard+1), func(t *testing.T) {
						has, timed := r.start(t, fixture)
						all, lacks, resets := leftCases(has, timed, r.pooled)
						var cases []leftCase
						for i, c := range all {
							if i%leftShards == r.shard {
								cases = append(cases, c)
							}
						}
						var fixed []leftFixed
						if r.shard == 0 {
							fixed = r.fixedCases()
						}
						r.entries, r.fixed = len(cases), len(fixed)
						for _, name := range lacks {
							t.Logf("left-setting server lacks %s", name)
						}
						for _, name := range resets {
							t.Logf("left-setting pooler resets %s", name)
						}
						r.run(t, cases, fixed)
					})
				})
			}
			shards.Wait()
		})
	}
}
