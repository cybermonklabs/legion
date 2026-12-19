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
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/lockwaittest"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// noOwnedServers is what the owned-server tests say where LEGION_TEST_POSTGRES16,
// LEGION_TEST_POSTGRES18 or LEGION_TEST_PGBOUNCER names no pinned program (program): a skip under
// go test, and a failure under Bazel or on GitHub Actions.
const noOwnedServers = "the test cannot start its owned PostgreSQL servers and the PgBouncer in front of each. " +
	"It runs as a Bazel test target of this package (the left-setting matrix as ompsessions_left_settings_test, " +
	"the other four tests in ompsessions_test), whose env names the pinned PostgreSQL 16.16, PostgreSQL 18.7 and " +
	"PgBouncer 1.25.2 of //bazel/postgres in its runfiles."

// The test's waits, which give a left time limit time to act inside a transaction of the client,
// whose own statements end before one would. The time limits among the entries (statement_timeout,
// lock_timeout, idle_in_transaction_session_timeout and transaction_timeout) are durations, so only
// a timed case waits (leftCase): one whose entry is a parameter whose value is a duration. The
// admin holds the row of the case's session FOR UPDATE while the client's Append waits for it, for
// leftRowHold from the moment the watcher sees the Append wait (heldAppend), which a left
// statement_timeout or lock_timeout of 50 ms cancels. The tracer waits leftPause, sending nothing,
// at two places in the transaction of the case's first operation, Written with the tables missing,
// where a left idle_in_transaction_session_timeout of 50 ms ends the connection: between its
// opening and work, and before the ROLLBACK that follows its refused work.
const (
	leftRowHold = 150 * time.Millisecond
	leftPause   = 150 * time.Millisecond
)

// leftBound bounds each of the test's waits for the server to show what a backend did: for a
// backend to leave pg_stat_activity once its client's Terminate went, for the server's log to hold
// a line the test's own statement wrote, and for the client's Append to wait for the row the admin
// holds.
const leftBound = 10 * time.Second

// leftServerPort is each owned PostgreSQL server's port, which names its unix socket in its directory:
// .s.PGSQL.5432.
const leftServerPort = 5432

// leftLogSettings are the settings each owned PostgreSQL server starts with beside its socket's,
// those the log rule reads (clientStatementsInLog): jsonlog, one file (log/server.json in the
// socket's directory, never rotated), a line for each statement when it ends
// (log_min_duration_statement = 0), and the statement's text on each ERROR line.
func leftLogSettings(socketDir string) []string {
	return []string{
		"-c", "log_destination=jsonlog", "-c", "logging_collector=on", "-c", "log_directory=" + filepath.Join(socketDir, "log"),
		"-c", "log_filename=server.log", "-c", "log_rotation_age=0", "-c", "log_rotation_size=0",
		"-c", "log_min_duration_statement=0", "-c", "log_min_error_statement=error",
	}
}

// The PgBouncer entries of a pooled run (startLeftPool), each to the server as its superuser,
// postgres, so that a client of a pool may leave every entry and send SET SESSION AUTHORIZATION:
// leftset and leftset4 reach the one database leftset with one server connection and with four,
// and leftset_ro reaches leftset_ro with one.
const (
	poolSet   = "leftset"
	poolSet4  = "leftset4"
	poolSetRO = "leftset_ro"
)

// leftNames are the logins and databases prepareLeftServer makes on the server: client, the
// client's login on the direct run, which makes and owns the tables in database as a pod's agent
// login may; lockedOut, a login with CONNECT and no right on public or the tables; and readOnly,
// which defaults each transaction to read-only. The role with no right on the tables is
// LeftSettings' own (noRightsRole).
type leftNames struct {
	client, lockedOut, database, readOnly string
}

// leftServerNames are the roles and databases in each owned server's isolated cluster.
var leftServerNames = leftNames{client: "legion_client", lockedOut: "left_locked_out", database: "leftset", readOnly: "leftset_ro"}

// leftServer holds the URLs of the test's superuser on names.database (admin), on names.readOnly
// (adminRO) and on a database no case writes (maintenance); of the client's login on names.database
// and names.readOnly, and of names.lockedOut on names.database, directly; and of the PgBouncer
// entries and admin console. log is the server's jsonlog, psql the psql of the server's own tree,
// and socketDir the directory of the server's unix socket.
type leftServer struct {
	names                              leftNames
	admin, adminRO, maintenance        string
	client, clientRO, lockedOut        string
	pooled, pooled4, pooledRO, console string
	log, psql, socketDir               string
}

// postgresFixture pairs the version a pinned PostgreSQL must report with the variable that names
// its bin/postgres in the test's runfiles.
type postgresFixture struct {
	version, env string
}

var (
	postgres16 = postgresFixture{"16.16", postgres16Env}
	postgres18 = postgresFixture{"18.7", postgres18Env}
)

// startLeftServers starts the PostgreSQL of each of fixtures, the pinned tree its variable names
// (program), as a child process of the test (startOwned), as startPool starts the pool: the test's
// own user, and a unix socket alone, in a directory of the test's own (testtmp.Dir), with no TCP
// address at all. The initdb beside each postgres makes its cluster first: trust for every
// connection, since the socket's directory is the test's alone, mode 0700; UTF8 and the C locale
// whatever the machine's is; UTC, which TZ gives initdb so that it reads no zone of the machine's;
// and nothing synced to disk (--no-sync). Each server takes leftLogSettings, and fsync and
// full_page_writes off: its data directory is the test's own (t.TempDir), gone with it, so the two
// spare it the flushes of each commit and of the checkpoints that each database's creation with
// strategy file_copy takes (prepareLeftServer); both are parameters of context sighup, which no
// client can leave, and each opening of the client still sets synchronous_commit (open.go). The
// initdbs run side by side, and each server starts once its own initdb has ended, without waiting
// for another server to answer. It then waits for each server to answer, makes its logins and
// databases (prepareLeftServer) and holds it to its fixture's version, and answers the servers in
// fixtures' order. startLeftPool starts PgBouncer in front of one.
func startLeftServers(t *testing.T, fixtures ...postgresFixture) []leftServer {
	t.Helper()
	postgres := make([]string, len(fixtures))
	for i, fixture := range fixtures {
		postgres[i] = program(t, fixture.env, noOwnedServers)
	}
	if err := refuseRoot(os.Getuid()); err != nil {
		t.Fatal(err)
	}
	port := strconv.Itoa(leftServerPort)
	servers, data := make([]leftServer, len(fixtures)), make([]string, len(fixtures))
	initdbs, initdbOutputs := make([]*exec.Cmd, len(fixtures)), make([]bytes.Buffer, len(fixtures))
	for i, fixture := range fixtures {
		dir := testtmp.Dir(t, ".s.PGSQL."+port)
		direct := func(login, database string) string {
			address, err := socketURL(login, "", database, dir, port)
			if err != nil {
				t.Fatal(err)
			}
			return address
		}
		names, bin := leftServerNames, filepath.Dir(postgres[i])
		servers[i] = leftServer{
			names: names, admin: direct("postgres", names.database), adminRO: direct("postgres", names.readOnly),
			maintenance: direct("postgres", "postgres"), client: direct(names.client, names.database),
			clientRO: direct(names.client, names.readOnly), lockedOut: direct(names.lockedOut, names.database),
			log: filepath.Join(dir, "log", "server.json"), psql: filepath.Join(bin, "psql"), socketDir: dir,
		}
		data[i] = filepath.Join(t.TempDir(), "data")
		initdb := exec.Command(filepath.Join(bin, "initdb"), "--pgdata="+data[i], "--username=postgres", "--auth=trust", "--encoding=UTF8",
			"--no-locale", "--no-sync", "--no-instructions")
		initdb.Env = append(os.Environ(), "TZ=UTC")
		initdb.Stdout, initdb.Stderr = &initdbOutputs[i], &initdbOutputs[i]
		if err := initdb.Start(); err != nil {
			t.Fatalf("start initdb of PostgreSQL %s: %v", fixture.version, err)
		}
		initdbs[i] = initdb
		// A test that ends before it waited for this initdb waits for it here, so that the removal of
		// its t.TempDir, a cleanup registered before this one and so run after it, finds no initdb
		// still writing there.
		t.Cleanup(func() {
			if initdb.ProcessState == nil {
				_ = initdb.Wait()
			}
		})
	}
	owned := make([]*ownedServer, len(fixtures))
	for i, fixture := range fixtures {
		what := "PostgreSQL " + fixture.version
		if err := initdbs[i].Wait(); err != nil {
			t.Fatalf("initdb of %s: %v\n%s", what, err, initdbOutputs[i].Bytes())
		}
		dir := servers[i].socketDir
		cmd := exec.Command(postgres[i], append([]string{"-D", data[i], "-p", port, "-c", "listen_addresses=", "-c", "unix_socket_directories=" + dir,
			"-c", "fsync=off", "-c", "full_page_writes=off"}, leftLogSettings(dir)...)...)
		owned[i] = startOwned(t, what, syscall.SIGINT, cmd)
	}
	for i, fixture := range fixtures {
		server := servers[i]
		awaitConnection(t, owned[i], server.maintenance)
		prepareLeftServer(t, server)
		if version := postgresVersion(t, connectFor(t, server.maintenance)); version != fixture.version {
			t.Fatalf("the pinned server reported PostgreSQL %s, want %s", version, fixture.version)
		}
	}
	return servers
}

// startLeftPool starts PgBouncer 1.25.2, the pinned program LEGION_TEST_PGBOUNCER names (program),
// in front of server through its socket, and sets server's PgBouncer URLs: pool_mode = transaction,
// max_prepared_statements = 1000, server_round_robin = 0, its three entries, and postgres both its
// one login, which it trusts (its socket's directory is the test's alone too), and its admin, so
// that the test reads SHOW VERSION and sends RECONNECT on its admin console.
func startLeftPool(t *testing.T, server *leftServer) {
	t.Helper()
	names := server.names
	poolDir := startPool(t, program(t, pgbouncerEnv, noOwnedServers), poolTarget{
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

// noRightsRole is the role LeftSettings' role entry leaves, SET ROLE <role>, which
// prepareLeftServer makes with no right on the tables.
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

// readOnlyID and readOnlySession are the session leftNames.readOnly holds, which prepareLeftServer
// writes before the database defaults to read-only: readOnlyContent, last written at readOnlyAt.
const (
	readOnlyID      = "left-read-only"
	readOnlySession = leftFolder + "/2026-11-27T11-00-00-000Z_" + readOnlyID + ".jsonl"
	readOnlyContent = "{\"type\":\"session\",\"version\":3,\"id\":\"left-read-only\"}\n{\"type\":\"message\",\"message\":{\"content\":\"schön\"}}\n"
)

// readOnlyAt is when readOnlySession was written, as its row's mtime_ms holds it.
var readOnlyAt = time.Date(2026, 11, 27, 11, 0, 0, 0, time.UTC).UnixMilli()

// prepareLeftServer makes, as the test's superuser, what the cases need: the client's login, to
// which the role without rights (noRightsRole) is granted, so that SET ROLE of it is allowed; the
// login locked out of every table; and the two databases, each made as docs/testing.md asks
// (strategy file_copy, then testdb.WithoutJIT). In each, public grants nothing to PUBLIC and USAGE
// and CREATE to the client's login, so that the client makes and owns the tables in names.database,
// as a pod's agent login may, and neither the login locked out nor the role without rights reaches a
// table. names.readOnly gets Oh My Pi's two tables, which the client's login may read and write,
// with readOnlySession in them, and only then default_transaction_read_only = on, so that no session
// starts on it before the default does: a database default reaches only the sessions that start
// after it, and on names.database it would make every later case read-only.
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
	run(s.adminRO, slices.Concat(schema, createTables, []string{
		"GRANT SELECT, INSERT, UPDATE, DELETE ON public.omp_session_files, public.omp_session_files_parts TO " + n.client,
		fmt.Sprintf("INSERT INTO public.omp_session_files (path, content, mtime_ms, byte_len) VALUES ('%s', '%s', %d, %d)",
			readOnlySession, readOnlyContent, readOnlyAt, len(readOnlyContent)),
	})...)
	run(s.maintenance, "ALTER DATABASE "+n.readOnly+" SET default_transaction_read_only = on")
}

// leftFolder is the session folder of every session the test writes.
const leftFolder = podSessions + "/--legion-workspaces-left-setting--"

// leftSession is the path and the id of the session of the run's case n.
func leftSession(n int) (path, id string) {
	id = fmt.Sprintf("left-%03d", n)
	return leftFolder + "/2026-11-27T12-00-00-000Z_" + id + ".jsonl", id
}

// What each case writes, each holding a multi-byte character: the session Import copies, what
// Append adds to it and what Replace writes in its place, each at its own mtime; and content with a
// NUL byte, which no text value holds, so the Import of it is refused and writes nothing.
var (
	leftFirst      = []byte("{\"type\":\"session\",\"version\":3,\"id\":\"left\"}\n{\"type\":\"message\",\"message\":{\"content\":\"grüß dich\"}}\n")
	leftAppended   = []byte("{\"type\":\"message\",\"message\":{\"content\":\"größer\"}}\n")
	leftReplaced   = []byte("{\"type\":\"session\",\"version\":3,\"id\":\"left\"}\n{\"type\":\"compaction\",\"summary\":\"über alles\"}\n")
	leftNUL        = []byte("{\"type\":\"session\"}\x00\n")
	leftFirstAt    = time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	leftAppendedAt = leftFirstAt.Add(time.Minute)
	leftReplacedAt = leftFirstAt.Add(2 * time.Minute)
)

// poolerResets are the six parameters every PgBouncer release resets for each client: DateStyle,
// client_encoding, TimeZone, standard_conforming_strings and application_name, which it always
// tracks, and IntervalStyle, which track_extra_parameters adds (src/varcache.c, src/main.c,
// src/proto.c and src/objects.c at pgbouncer_1_24_1). PgBouncer sets each on the server connection
// to the next client's own value before that client's query, so what another client left of them
// never reaches the client, and the pooled run has no case for them.
var poolerResets = []string{"DateStyle", "client_encoding", "TimeZone", "standard_conforming_strings", "application_name", "IntervalStyle"}

// leftCase is one case a run leaves on the server connection the client then gets: its subtest's
// name; its LeftSettings entry, "" for none; the session-level statement that leaves it; and probe,
// an SQL expression of one text value that reads the entry as the backend then has it, "" for none.
// superuser has the direct run's client sign in as the test's superuser, the one login that may send
// the left statement, where it signs in as the client's login otherwise; unrepairable is a left
// statement under which the client cannot repair the connection, which the case wants closed
// (closed) where an entry's case wants it kept (pid); timed is an entry whose value is a duration
// (userSettings), the case that waits leftPause and leftRowHold.
type leftCase struct {
	name, entry, left, probe       string
	superuser, unrepairable, timed bool
}

// leftCases are a run's cases of LeftSettings: one for each parameter the server has (has, its
// names of context user), for role and for each temporary table, less poolerResets on the pooled
// run; timed are the parameters whose value is a duration. lacks are the parameters the server
// lacks, and resets the ones the pooled run leaves out.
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

// requireTimed fails a run in which no case waits: a userSettings that read no parameter as a
// duration would otherwise pass every timeout case without the waits that prove it.
func requireTimed(t testing.TB, run string, cases []leftCase) {
	t.Helper()
	if !slices.ContainsFunc(cases, func(c leftCase) bool { return c.timed }) {
		t.Fatalf("the %s run of LeftSettings has no timed case: userSettings read no parameter of context user as a duration", run)
	}
}

// userSettings are the names of the server's parameters of context user, read on conn, a
// connection that loaded no library: a DO block would load PL/pgSQL, whose four parameters of that
// context then show in its backend alone. A name LeftSettings lacks fails the test here, before any
// case runs: the list must hold the whole class of the server the test runs on. timed are those
// whose unit is one of time, as the server reads them.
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

// The conditions of a case, each computed apart and named when it fails:
// operations, each operation answered what it reports; data, the admin reads in the tables what the
// client reported writing, byte for byte; temp, each temporary table of the client's backend holds
// no row; app, the client's transaction reads legion-session-client as its application_name, and
// so does pg_stat_activity for its backend while it waits for a row; isolation, the transaction
// reads read committed; pid, after the case the client's backend is the one the entry was left on,
// which still holds the entry; and closed, each backend the client could not repair is gone.
const (
	condOperations = "operations"
	condData       = "data"
	condTemp       = "temp"
	condApp        = "app"
	condIsolation  = "isolation"
	condPID        = "pid"
	condClosed     = "closed"
)

// leftConditions are the conditions in the order a case reports them.
var leftConditions = []string{condOperations, condData, condTemp, condApp, condIsolation, condPID, condClosed}

// leftOutcome is what a case found: the conditions it computed, with what is wrong with each, none
// for one that held.
type leftOutcome struct {
	checked  map[string]bool
	failures map[string][]string
}

// newLeftOutcome is a case's outcome, which computes conditions.
func newLeftOutcome(conditions ...string) *leftOutcome {
	o := &leftOutcome{checked: map[string]bool{}, failures: map[string][]string{}}
	for _, condition := range conditions {
		o.checked[condition] = true
	}
	return o
}

// fail records what is wrong with condition.
func (o *leftOutcome) fail(condition, format string, args ...any) {
	o.checked[condition] = true
	o.failures[condition] = append(o.failures[condition], fmt.Sprintf(format, args...))
}

// failed reports whether condition failed.
func (o *leftOutcome) failed(condition string) bool { return len(o.failures[condition]) > 0 }

// failure is what is wrong with condition, "" where it held.
func (o *leftOutcome) failure(condition string) string {
	return strings.Join(o.failures[condition], "; ")
}

// summary is each condition the case computed, with pass or fail.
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

// insideRead is the statement packageClient's inside sends, one of the test's own.
const insideRead = testMark + "SELECT pg_catalog.current_setting('application_name'), pg_catalog.current_setting('transaction_isolation'), " +
	"pg_catalog.pg_backend_pid()"

// packageClient is the package's own client: each operation is the exported function of its name on
// c, and inside runs through inTransaction, as a function of the package does.
type packageClient struct{ c *Conn }

func (p packageClient) written(ctx context.Context, path string) (time.Time, bool, error) {
	return Written(ctx, p.c, path)
}

func (p packageClient) findByID(ctx context.Context, id string) (string, bool, error) {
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

func (p packageClient) conn() *pgx.Conn { return p.c.c }

// pauseInNextTransaction waits before the first work statement after the opening.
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

// The outcomes of the first operation and its opening and rollback.
const (
	firstWritten  = "Written with the tables missing"
	firstBegin    = "the BEGIN of Written with the tables missing"
	firstRollback = "the ROLLBACK after Written with the tables missing"
)

// pauseBeforeRollback waits before the ROLLBACK that follows a work error.
func pauseBeforeRollback() func(sql string) {
	paused := false
	return func(sql string) {
		if !paused && strings.EqualFold(sql, "rollback") {
			paused = true
			time.Sleep(leftPause)
		}
	}
}

// ended is how a statement the tracer noted ended: whether it was sent, and its error, nil where the
// server took it.
type ended struct {
	sent bool
	err  error
}

// transactionEnds has trace note how the opening of the next transaction its connection opens ends
// and how the next ROLLBACK it sends ends, and answers a function that stops the noting and
// reports both. pgx's BeginTxFunc and the client's helper both drop a failed ROLLBACK's error, and
// an operation's error does not say which of its statements failed, so the operation that sent them
// cannot report either.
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

// movedOnRefusal accepts one statement-timeout refusal when its retry succeeds.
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

// statementTimeoutSource reads where a backend's statement_timeout comes from: "session" where a SET
// of its session's own set it.
const statementTimeoutSource = "(SELECT source FROM pg_catalog.pg_settings WHERE name = 'statement_timeout')"

// backendReads is the backend a statement on conn reaches and probe, an expression of one text
// value, as it reads there ("" for no probe), in one statement of the test's own (ownRead).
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

// ownRead runs read, a read of the test's own on a backend that may hold a left statement_timeout
// of 50 ms, again while that timeout cancels it (SQLSTATE 57014), until leftBound has passed. A
// statement after the left SET runs under it, a BEGIN or a SET LOCAL as much as a read, so no
// statement can read the backend out of its reach, and on a slow server a read runs past 50 ms.
// A cancelled read changes nothing on the backend, so its next try reads the backend as it was.
// read sends each statement on the unnamed prepared statement (pgx's QueryExecModeExec), which
// leaves no named one behind on the server or in PgBouncer for its next try to collide with; the
// simple protocol would too, but pgx refuses it under a left client_encoding or
// standard_conforming_strings.
func ownRead(read func() error) error {
	for start := time.Now(); ; {
		err := read()
		if sqlstate(err) != "57014" || time.Since(start) >= leftBound {
			return err
		}
	}
}

// sqlstate is the SQLSTATE err carries, "" for none.
func sqlstate(err error) string {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return pgErr.Code
	}
	return ""
}

// stored is the row the tables hold at path, as admin reads it byte for byte, with its parts in
// offset order: "no row" where they hold none.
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

// storedRow is what stored answers for a row of content, byteLen and mtime, with parts, each
// <offset>:<content>.
func storedRow(content string, byteLen int, mtime time.Time, parts ...[2]string) string {
	shown := make([]string, len(parts))
	for i, part := range parts {
		shown[i] = fmt.Sprintf("%s:%q", part[0], part[1])
	}
	return fmt.Sprintf("content %q, byte_len %d, mtime_ms %d, parts [%s]", content, byteLen, mtime.UnixMilli(), strings.Join(shown, " "))
}

// noRow is what stored answers for a path the tables hold nothing at.
const noRow = "no row, parts []"

// temporaryFailure is what is wrong with the temporary tables of the backend conn reaches, "" for
// nothing: each must hold no row, since every statement of the client names public.<table> and
// pg_temp is last on the search_path the openings pin.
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

// leftRun is one run of the test, direct or through PgBouncer, on a server of its own (start), and
// what it counted: its cases, the ones that failed and the ones that skipped, and the entries and
// fixed cases it must run; what the log rule found for the backends the client's transactions ran
// on (pids), with exactly each opening the client sent (openings); and the versions its server and
// its PgBouncer reported.
type leftRun struct {
	name     string
	pooled   bool
	server   leftServer
	noRights string
	// admin is the test's superuser on the cases' database, directly, and watcher a second such
	// connection, which reads pg_stat_activity while admin holds a row; adminRO is the superuser on
	// the read-only database; console is PgBouncer's admin console, nil on the direct run.
	admin, watcher, adminRO, console *pgx.Conn
	sessions                         int
	pids                             map[uint32]bool
	openings                         int
	cases, failed, skipped           int
	entries, fixed                   int
	statements, other                int
	postgres, pgbouncer              string
}

// start starts the run's own server for fixture (startLeftServers), with PgBouncer in front of it
// where the run is pooled (startLeftPool), so that no backend, log line or table of one run is
// another's, and each server serves one run's statements at a time, as it did when the runs took
// turns on one. It opens the run's own connections, reads the server's version and PgBouncer's, and
// answers the server's parameters of context user and those of them whose value is a duration
// (userSettings).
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

// connectFor is a connection to address of the test's own, closed when the test ends.
func connectFor(t *testing.T, address string) *pgx.Conn {
	t.Helper()
	conn, err := pgx.Connect(context.Background(), address)
	if err != nil {
		t.Fatalf("connect for the test's own statements: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}

// session is the path and the id of the run's next session, one of the case's own.
func (r *leftRun) session() (path, id string) {
	r.sessions++
	return leftSession(r.sessions)
}

// record keeps, for the log rule, the backends a case's client ran on and the openings it sent:
// on the direct run each backend the tracer saw a statement go to, and through PgBouncer, whose
// client connections carry no server's pid, the server backends the test read.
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

// gone reports whether every one of pids left pg_stat_activity within leftBound.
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

// onBackend runs read on a connection to the backend the client's server connection is: directly
// the client's own, and through PgBouncer a further client of the pool address, which PgBouncer
// hands the pool's one server connection.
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

// operate runs the client's operations and reports the opening, read and waiting backends.
func (r *leftRun) operate(t *testing.T, client packageClient, trace *tracer, o *leftOutcome, timed bool) (inside, waited uint32, begin ended) {
	t.Helper()
	ctx := context.Background()
	path, id := r.session()
	refused := strings.TrimSuffix(path, ".jsonl") + "-nul.jsonl"
	if _, err := r.admin.Exec(ctx, "DROP TABLE IF EXISTS public.omp_session_files, public.omp_session_files_parts"); err != nil {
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
	if outcome, err := client.importSession(ctx, path, leftFirst, leftFirstAt); err != nil || outcome != Copied {
		o.fail(condOperations, "Import = %q, %v; want %q", outcome, err, Copied)
	}
	if got, want := stored(ctx, r.admin, path), storedRow(string(leftFirst), len(leftFirst), leftFirstAt); got != want {
		o.fail(condData, "after Import the tables hold %s; want %s", got, want)
	}
	if at, found, err := client.written(ctx, path); err != nil || !found || !at.Equal(leftFirstAt) {
		o.fail(condOperations, "Written = %v, %t, %v; want the session at %v", at, found, err, leftFirstAt)
	}
	if got, found, err := client.findByID(ctx, id); err != nil || !found || got != path {
		o.fail(condOperations, "FindByID(%q) = %q, %t, %v; want %q", id, got, found, err, path)
	}
	content, found, err := client.read(ctx, path)
	if err != nil || !found || !bytes.Equal(content, leftFirst) {
		o.fail(condOperations, "Read = %q, %t, %v; want %q", content, found, err, leftFirst)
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
	waited, shown, err := r.heldAppend(ctx, client, path, o, timed)
	if err != nil {
		o.fail(condApp, "pg_stat_activity never showed a backend waiting for the row the admin held (%v)", err)
	} else if shown != clientName {
		o.fail(condApp, "while it waited for the row, pg_stat_activity showed backend %d's application_name as %q, want %q", waited, shown, clientName)
	}
	saved := int64(len(leftFirst))
	if got, want := stored(ctx, r.admin, path), storedRow(string(leftFirst), len(leftFirst)+len(leftAppended), leftAppendedAt,
		[2]string{strconv.Itoa(len(leftFirst)), string(leftAppended)}); got != want {
		o.fail(condData, "after Append the tables hold %s; want %s", got, want)
	}
	saved += int64(len(leftAppended))
	if err := client.replace(ctx, path, saved, leftReplaced, leftReplacedAt); err != nil {
		o.fail(condOperations, "Replace = %v", err)
	}
	if got, want := stored(ctx, r.admin, path), storedRow("", len(leftReplaced), leftReplacedAt, [2]string{"0", string(leftReplaced)}); got != want {
		o.fail(condData, "after Replace the tables hold %s; want %s", got, want)
	}
	if content, found, err := client.read(ctx, path); err != nil || !found || !bytes.Equal(content, leftReplaced) {
		o.fail(condOperations, "Read after Replace = %q, %t, %v; want %q", content, found, err, leftReplaced)
	}
	return inside, waited, begin
}

// heldAppend runs the client's Append to the session at path while the admin holds its row FOR
// UPDATE, and answers the backend the watcher read in pg_stat_activity waiting for that row, the
// one the admin's transaction blocks, and its application_name there, or 0, "" and why the watcher
// never saw a backend wait, or why the admin could not hold the row. The caller holds that backend
// to the client's (entryCase). The admin holds the row until the watcher sees a backend wait for
// it, and where timed from then on for leftRowHold, so the Append waits at least that long however
// late its statements reach the server. The watcher stops at leftBound, or once the Append returned
// without being seen waiting.
func (r *leftRun) heldAppend(ctx context.Context, client packageClient, path string, o *leftOutcome, timed bool) (uint32, string, error) {
	lock, err := r.admin.Begin(ctx)
	if err != nil {
		return 0, "", err
	}
	holder := r.admin.PgConn().PID()
	var one int
	if err := lock.QueryRow(ctx, "SELECT 1 FROM public.omp_session_files WHERE path = $1 FOR UPDATE", path).Scan(&one); err != nil {
		_ = lock.Rollback(ctx)
		if err := client.appendTo(ctx, path, int64(len(leftFirst)), leftAppended, leftAppendedAt); err != nil {
			o.fail(condOperations, "Append = %v", err)
		}
		return 0, "", fmt.Errorf("hold the session's row: %w", err)
	}
	done := make(chan error, 1)
	go func() { done <- client.appendTo(ctx, path, int64(len(leftFirst)), leftAppended, leftAppendedAt) }()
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
		time.Sleep(leftRowHold)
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

// entryCase runs c, a case of an entry (or the empty search_path, or the unrepairable server
// connection): it leaves c on the connection, runs the client's operations, and checks the results.
//
// An entry's case wants the client on the backend the entry was left on throughout (pid), and the
// backend that waited for the row the admin held to be the client's (app). The statement_timeout
// case alone also accepts the one move inTransaction makes by design when the server refuses an
// opening (acceptsMove, movedOnRefusal): a left statement_timeout of 50 ms can cancel the opening on
// a slow server before the opening resets it, which the opening's order has allowed since before
// the savepoint (11a11906). Where that opening is the case's first, the BEGIN of Written with the
// tables missing, its refusal fails operations in no case but that one (firstOpeningFails). After
// that move the case wants the backend the entry was left on gone, the client on its new
// connection with no statement_timeout of the session's own there, and the backend that waited for
// the row to be the client's before the move or the new one.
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
		if left, leftValue, err = leaveOn(ctx, conn.c, c); err != nil {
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
	// moved is the one move to a new connection a case accepts (acceptsMove); every other case
	// wants the client on the backend the entry was left on.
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

// leaveOn sends c's left statement on conn, one of the test's own, and answers the backend it went
// to and c's probe as that backend then reads it.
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

// fourInARow is the direct run's case of four unrepairable server connections in a row: the
// client's connection is left_locked_out's, which reaches no table, and so is each one it opens in
// its place, so each try of its first call answers 42501 and is closed. The call fails after 4
// closes, naming 42501 and the 4 tries, and the 4 backends are gone.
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
	if err == nil || !strings.Contains(err.Error(), "SQLSTATE 42501") || !strings.Contains(err.Error(), fmt.Sprintf("%d tries", tries)) {
		o.fail(condOperations, "Written as a login locked out of every table = %v, %t, %v; want it to fail after %d tries naming SQLSTATE 42501",
			at, found, err, tries)
	}
	if connects != tries-1 || len(pids) != tries || !distinct(pids) {
		o.fail(condClosed, "the client opened %d new connections and its transaction on backends %v; want %d opened and %d distinct backends",
			connects, pids, tries-1, tries)
	}
	if !r.gone(t, pids...) {
		o.fail(condClosed, "the backends %v the client closed are not all gone from pg_stat_activity", pids)
	}
	if !conn.IsClosed() {
		o.fail(condClosed, "after the fourth failure the Conn is open, want its connection closed")
	}
	return o
}

// poolOfFour is the pooled run's case of a pool of four server connections, three unrepairable
// (pool leftset4): the test holds four clients of the pool, each in BEGIN and so on a server
// connection of its own, sends SET SESSION AUTHORIZATION of the role without rights in three, and
// commits the clean one first and then the three, so that PgBouncer, which hands out the server
// connection released last first (server_round_robin = 0), gives the client the three first. One
// write then succeeds after exactly 3 closes, on the clean one, and the three are gone.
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

// readOnlyDefault is the case of the database's read-only default (names.readOnly, a database of
// its own: prepareLeftServer says why), on both runs: each write answers *ReadOnlyDefaultError, each
// read answers the session the database holds, the tables still hold their one row, and the
// client's backend is the one it started on and still in pg_stat_activity, with no connection
// opened in its place.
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
	path, _ := r.session()
	refused := func(what string, err error) {
		var refusal *ReadOnlyDefaultError
		if !errors.As(err, &refusal) {
			o.fail(condOperations, "%s under the database's read-only default = %v; want *ReadOnlyDefaultError", what, err)
		}
	}
	refused("CreateTables", client.createTables(ctx))
	_, err = client.importSession(ctx, path, leftFirst, leftFirstAt)
	refused("Import", err)
	refused("Append", client.appendTo(ctx, readOnlySession, int64(len(readOnlyContent)), leftAppended, leftAppendedAt))
	refused("Replace", client.replace(ctx, readOnlySession, int64(len(readOnlyContent)), leftReplaced, leftReplacedAt))
	if at, found, err := client.written(ctx, readOnlySession); err != nil || !found || at.UnixMilli() != readOnlyAt {
		o.fail(condOperations, "Written under the read-only default = %v, %t, %v; want the session at %d", at, found, err, readOnlyAt)
	}
	if got, found, err := client.findByID(ctx, readOnlyID); err != nil || !found || got != readOnlySession {
		o.fail(condOperations, "FindByID under the read-only default = %q, %t, %v; want %q", got, found, err, readOnlySession)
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

// leftFixed is one of a run's fixed cases: its name, how it runs, and whether it leaves what it
// left on the server connection of the pool leftset, which the pooled run then renews.
type leftFixed struct {
	name   string
	run    func(t *testing.T) *leftOutcome
	renews bool
}

// The names of the fixed cases.
const (
	unrepairableCase = "an unrepairable server connection"
	readOnlyCase     = "the database's read-only default"
)

// unrepairable is the fixed case of one server connection the client cannot repair: SET SESSION
// AUTHORIZATION of the role without rights, which only a superuser may send, so that the
// transaction's SET LOCAL role TO DEFAULT runs it as that role. Directly, the client's connection is
// the test's superuser's, on which the test sent the statement, and the one the client opens in its
// place is clean; through PgBouncer, the test sends it through leftset.
func (r *leftRun) unrepairable() leftCase {
	return leftCase{name: unrepairableCase, left: "SET SESSION AUTHORIZATION " + r.noRights, superuser: true, unrepairable: true}
}

// fixedCases are the run's fixed cases: an empty search_path, one unrepairable server connection,
// four in a row directly or the pool of four through PgBouncer, and the database's read-only
// default.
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

// subtest runs a case as a subtest of t, which fails naming each condition that failed, and counts
// it, and whether it failed or skipped.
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

// renew makes PgBouncer close the server connection of the pool leftset, on which the case before
// left what it left, so that the next case gets a new backend, which holds nothing of it: RECONNECT
// on the admin console marks it, and the next query of a client of the pool makes PgBouncer close
// it with a Terminate rather than hand it out again ("obsolete connection", find_server in
// src/objects.c at pgbouncer_1_25_2). That client signs in before the RECONNECT: one that signs in
// after it waits for a new server connection, which PgBouncer then hands out first, and the marked
// one stays open until PgBouncer's next maintenance pass, which it schedules three times a second
// (check_unused_servers in src/janitor.c). It answers what is wrong, "" for nothing: a client of the
// pool must then reach a new backend, and the old one must be gone from pg_stat_activity.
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

// run runs the run's cases (the entries it covers, then its fixed cases), each a subtest of t,
// and at the end holds the log rule over what the server logged for the backends the
// client's transactions ran on (holdLog). Through PgBouncer, each subtest that left something on
// the pool leftset's one server connection is followed by renew, which closes it, so no case runs
// on what another left: a run whose renew fails stops there.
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

// holdLog holds the server's log to naming the client on each of its statements, so that a reader
// of the log can tell them from any other client's: each statement of each transaction of the
// client shows legion-session-client (clientStatementsInLog over the backends the client's
// transactions ran on). The recognized opening counts, recorded per backend, must sum to exactly
// the openings the client sent. It reads the log once a statement the watcher sent after the
// run is in it: the log collector writes what each backend sent it in order, and every backend of
// the client sent its lines before its answer, so by then the log holds them all.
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

// markedLog returns the log after a marker from the watcher has arrived.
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

// pgBouncerAnswer is PgBouncer's answer to SHOW VERSION on its admin console: PgBouncer
// <major>.<minor>.<patch> (PACKAGE_STRING, admin_show_version in src/admin.c).
var pgBouncerAnswer = regexp.MustCompile(`\APgBouncer ([0-9]+)\.([0-9]+)\.([0-9]+)\z`)

// pgBouncerVersion is PgBouncer's version as SHOW VERSION on its admin console answers it. The test
// fails on an answer of another shape, printing it, and at 1.26.0 or later, which resets
// default_transaction_read_only for each client and so would hide the fault the read-only cases are
// for (https://github.com/pgbouncer/pgbouncer/releases/tag/pgbouncer_1_26_0).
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

// postgresVersion is the server's version, the first word of server_version. The test fails below
// PostgreSQL 16.4 (server_version_num 160004), the first 16 release with
// restrict_nonsystem_relation_kind, which every opening sets.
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

// The client holds under each setting another client can leave on a server connection of the
// session database's pool, on PostgreSQL 16.16 and 18.7 directly and through PgBouncer 1.25.2
// in transaction mode, each run on a server the test starts for it alone, a pinned tree run as a
// child process of the test's own (leftRun.start), so the four runs go side by side. Each run has
// one case for each entry of LeftSettings the server has, role and each temporary table included,
// which the server's own parameters of context user must not outgrow (userSettings); the pooled run
// leaves out the six parameters PgBouncer resets for each client (poolerResets). Each case leaves
// its entry with the entry's session-level statement on the server connection the client then gets
// and runs the client's operations on it (operate): Written with the tables missing, in whose
// transaction a timed case waits leftPause after the BEGIN and again before the ROLLBACK,
// CreateTables, Import, Written, FindByID, Read, an Import PostgreSQL refuses, an Append while the
// admin holds the row, Replace and Read, each at a session of the case's own whose content holds a
// multi-byte character. It wants each condition to hold, each named when it fails: operations,
// data, temp, app, isolation and pid (leftConditions); the statement_timeout case alone accepts the
// client's move to a new connection after the server refused its opening, its first included
// (acceptsMove, firstOpeningFails, entryCase). Each run's fixed cases are an empty search_path, one
// server connection the client cannot repair, four in a row directly or a pool of four with three
// through PgBouncer, and the database's read-only default (fixedCases); and each run's count of
// cases must be its entries plus its fixed cases.
// At the end of each run the server's jsonlog shows legion-session-client on every statement of
// every transaction of the client (holdLog). Each version's last line is its summary, which CI's
// run of the test records.
//
// It reads no server's URL: it makes the servers it runs on, from the pinned programs
// LEGION_TEST_POSTGRES16, LEGION_TEST_POSTGRES18 and LEGION_TEST_PGBOUNCER name in its runfiles. A
// run outside Bazel names none, so there the test skips, saying so; under Bazel or with
// GITHUB_ACTIONS=true it fails instead (program).
func TestTheClientHoldsUnderEveryLeftSetting(t *testing.T) {
	t.Parallel()
	// Each run reads its programs again (startLeftServers, startLeftPool); this skips or fails the
	// test once, before its runs start side by side.
	for _, env := range []string{postgres16Env, postgres18Env, pgbouncerEnv} {
		program(t, env, noOwnedServers)
	}
	for _, fixture := range []postgresFixture{postgres16, postgres18} {
		t.Run(fixture.version, func(t *testing.T) {
			t.Parallel()
			runLeftSettings(t, fixture)
		})
	}
}

// runLeftSettings is TestTheClientHoldsUnderEveryLeftSetting on fixture: the direct run and the
// pooled run side by side, each on its own server (leftRun.start), with the class and its cases;
// and once both have ended, in a cleanup of t, their counts and the summary. A cleanup fails with
// Errorf alone: a FailNow there would end t before testing reports it.
func runLeftSettings(t *testing.T, fixture postgresFixture) {
	direct, pooled := &leftRun{name: "direct"}, &leftRun{name: "pooled", pooled: true}
	t.Cleanup(func() {
		for _, r := range []*leftRun{direct, pooled} {
			if want := r.entries + r.fixed; r.cases != want {
				t.Errorf("the %s run ran %d cases, want %d: %d entries the server has and %d fixed cases", r.name, r.cases, want, r.entries, r.fixed)
			}
		}
		t.Logf("left-setting summary postgresql=%s pgbouncer=%s direct cases=%d failed=%d skipped=%d statements=%d other-name=%d "+
			"pooled cases=%d failed=%d skipped=%d statements=%d other-name=%d", cmp.Or(direct.postgres, pooled.postgres), pooled.pgbouncer,
			direct.cases, direct.failed, direct.skipped, direct.statements, direct.other,
			pooled.cases, pooled.failed, pooled.skipped, pooled.statements, pooled.other)
	})
	for _, r := range []*leftRun{direct, pooled} {
		t.Run(r.name, func(t *testing.T) {
			t.Parallel()
			has, timed := r.start(t, fixture)
			cases, lacks, resets := leftCases(has, timed, r.pooled)
			requireTimed(t, r.name, cases)
			fixed := r.fixedCases()
			r.entries, r.fixed = len(cases), len(fixed)
			for _, name := range lacks {
				t.Logf("left-setting server lacks %s", name)
			}
			for _, name := range resets {
				t.Logf("left-setting pooler resets %s", name)
			}
			r.run(t, cases, fixed)
		})
	}
}
