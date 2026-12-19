package ompsessions

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The variables that name, as runfiles paths, the pinned servers the package's tests start as
// child processes of their own; this package's Bazel targets set them from //bazel/postgres
// (BUILD.bazel).
//
//   - postgres16Env: PostgreSQL 16.16's bin/postgres, with initdb and psql beside it. 16.4 is the
//     first 16 release with restrict_nonsystem_relation_kind, which every transaction of the session
//     client sets, so it stays at 16.4 or later.
//   - postgres18Env: PostgreSQL 18.7's bin/postgres, with initdb and psql beside it. The tests run
//     initdb themselves and preload none of the extensions the tree also carries.
//   - pgbouncerEnv: PgBouncer 1.25.2's bin/pgbouncer, with lib/ beside bin/ holding the libraries
//     it loads that the host may lack. 1.25.2 refuses search_path as a startup parameter, and 1.26.0
//     and later accept it and reset default_transaction_read_only for each client, so it stays at
//     1.25.2 while a pool the session database is reached through does.
const (
	postgres16Env = "LEGION_TEST_POSTGRES16"
	postgres18Env = "LEGION_TEST_POSTGRES18"
	pgbouncerEnv  = "LEGION_TEST_PGBOUNCER"
)

// serverReadiness bounds the wait for a server the test started, the pool or PostgreSQL, to answer
// a connection once it started.
const serverReadiness = 60 * time.Second

// noPool is what TestEveryPoolPinsItsSearchPath says when LEGION_TEST_PG_DSN names a server and
// LEGION_TEST_PGBOUNCER names no PgBouncer (program): a skip outside CI, and a failure on GitHub
// Actions, whose Bazel run of the package sets it, so a skip there would take the pooled leg out of
// the one run that holds it.
const noPool = "the pooled leg cannot start the PgBouncer it runs through. The session database's " +
	"pods reach it through a PgBouncer pool in transaction mode, which refuses search_path as a startup parameter and " +
	"gives a server connection, with the session settings another client left on it, to the next client, so a pin a " +
	"direct connection alone holds would pass here and fail there. Run the test as ompsessions_test, this package's Bazel " +
	"target, which names PgBouncer 1.25.2 in its runfiles: it starts the pool itself."

// program is the path of the pinned program whose runfiles path the variable env names, under
// RUNFILES_DIR, else TEST_SRCDIR, as Bazel sets them; why is what the test says without it. A run
// outside Bazel names none: there the test skips with why, and under GITHUB_ACTIONS=true it fails
// with it, the module's rule for an input CI provides (testbin's binary), since CI runs the test
// through Bazel, which always sets it. A variable that names no executable file in the runfiles
// fails the test.
func program(t *testing.T, env, why string) string {
	t.Helper()
	rel := os.Getenv(env)
	if rel == "" {
		if os.Getenv("GITHUB_ACTIONS") == "true" {
			t.Fatalf("%s names no pinned program, so %s", env, why)
		}
		t.Skipf("%s names no pinned program, so %s", env, why)
	}
	root := cmp.Or(os.Getenv("RUNFILES_DIR"), os.Getenv("TEST_SRCDIR"))
	if root == "" || !filepath.IsLocal(filepath.FromSlash(rel)) {
		t.Fatalf("%s=%s names no file in the test's runfiles: it must be a relative path under RUNFILES_DIR or TEST_SRCDIR, "+
			"and RUNFILES_DIR=%q, TEST_SRCDIR=%q", env, rel, os.Getenv("RUNFILES_DIR"), os.Getenv("TEST_SRCDIR"))
	}
	path := filepath.Join(root, filepath.FromSlash(rel))
	if info, err := os.Stat(path); err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
		t.Fatalf("%s names %s, which is no executable file in the test's runfiles (%v)", env, path, err)
	}
	return path
}

// ownedServer is a server the test runs as a child process of its own (startOwned), PostgreSQL or
// the pool: what names it in a failure, and log is the file that holds what it wrote on its
// standard output and standard error. exit is its Wait's answer, which holds once exited is closed.
type ownedServer struct {
	what, log string
	exited    chan struct{}
	exit      error
}

// output is what the server wrote, as its log holds it.
func (s *ownedServer) output() string {
	out, err := os.ReadFile(s.log)
	if err != nil {
		return fmt.Sprintf("(its log %s cannot be read: %v)", s.log, err)
	}
	return string(out)
}

// startOwned starts cmd, the server what names, as a child process of the test, with its output in
// a file of the test's own, and stops it when the test ends: it sends stop, the server's own
// shutdown (SIGINT, PostgreSQL's fast shutdown, or SIGQUIT, PgBouncer's immediate one), waits for it
// to exit (testwait.Receive) and fails the test unless it exited cleanly. stop is also its
// parent-death signal on Linux (startChild), so a test binary that ends without running its
// cleanups, killed or ended by go test's alarm, takes the server with it.
func startOwned(t *testing.T, what string, stop syscall.Signal, cmd *exec.Cmd) *ownedServer {
	t.Helper()
	server := &ownedServer{what: what, log: filepath.Join(t.TempDir(), "output.log"), exited: make(chan struct{})}
	out, err := os.OpenFile(server.log, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		t.Fatalf("make the log of %s: %v", what, err)
	}
	cmd.Stdout, cmd.Stderr = out, out
	err = startChild(cmd, stop)
	// The child holds a descriptor of its own.
	_ = out.Close()
	if err != nil {
		t.Fatalf("start %s: %v", what, err)
	}
	go func() {
		server.exit = cmd.Wait()
		close(server.exited)
	}()
	t.Cleanup(func() {
		if err := cmd.Process.Signal(stop); err != nil && !errors.Is(err, os.ErrProcessDone) {
			t.Errorf("send %s %s: %v", what, stop, err)
		}
		testwait.Receive(t, what+" to exit after "+stop.String(), server.exited)
		if server.exit != nil {
			t.Errorf("%s exited with %v; its log:\n%s", what, server.exit, server.output())
		}
	})
	return server
}

// pinnedPath is search_path as every transaction of the package must read it: pg_catalog, and
// the session's own temporary schema, which a name of a function or an operator never reaches.
// No schema another login can create in is on it.
const pinnedPath = "pg_catalog, pg_temp"

// transaction is what the pin check runs its read in: a helper that opens a transaction on conn,
// read-only where readOnly, and answers search_path as a statement inside it reads it.
type transaction func(ctx context.Context, conn *Conn, readOnly bool) (string, error)

// readSearchPath is the statement each transaction of the pin check reads search_path with.
const readSearchPath = "SELECT pg_catalog.current_setting('search_path')"

// pinnedRead is the package's own helper, inTransaction, reading search_path in its transaction.
func pinnedRead(ctx context.Context, conn *Conn, readOnly bool) (path string, err error) {
	err = inTransaction(ctx, conn, readOnly, func(p pinned) error {
		return p.queryRow(ctx, readSearchPath).Scan(&path)
	})
	return path, err
}

// unpinned is a transaction helper without the pin, the control TestEveryPoolPinsItsSearchPath
// must catch.
func unpinned(ctx context.Context, conn *Conn, readOnly bool) (path string, err error) {
	access := pgx.ReadWrite
	if readOnly {
		access = pgx.ReadOnly
	}
	err = pgx.BeginTxFunc(ctx, conn.c, pgx.TxOptions{AccessMode: access}, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, readSearchPath).Scan(&path)
	})
	return path, err
}

// startupPinned opens dsn with search_path as a startup parameter: a pin a direct connection
// holds for its whole session, and a pool in transaction mode refuses.
func startupPinned(ctx context.Context, dsn string) (*Conn, error) {
	config, err := pgx.ParseConfig(dsn)
	if err != nil {
		return nil, err
	}
	config.RuntimeParams["search_path"] = pinnedPath
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		return nil, err
	}
	return &Conn{c: conn}, nil
}

// pinFailure is what is wrong with a client's pin on the database dsn names, "" for nothing. The
// client opens its connection with open, and a read-only and a read-write transaction run through
// within must each read pinnedPath as search_path inside it, where a statement of the package
// runs: outside a transaction a client that pins each one reads the default.
func pinFailure(ctx context.Context, dsn string, open func(context.Context, string) (*Conn, error), within transaction) string {
	conn, err := open(ctx, dsn)
	if err != nil {
		return fmt.Sprintf("the client cannot connect: %v", err)
	}
	defer func() { _ = conn.Close(ctx) }()
	for _, readOnly := range []bool{true, false} {
		kind := "read write"
		if readOnly {
			kind = "read only"
		}
		path, err := within(ctx, conn, readOnly)
		if err != nil {
			return fmt.Sprintf("a %s transaction cannot read search_path: %v", kind, err)
		}
		if path != pinnedPath {
			return fmt.Sprintf("a %s transaction reads search_path %q, want %q", kind, path, pinnedPath)
		}
	}
	return ""
}

// pool is how startPool sets a PgBouncer up: its pool_mode, its server_lifetime in seconds, and
// its default_pool_size, which an entry with a pool_size of its own does not take (poolEntry).
type pool struct {
	mode     string
	lifetime int
	size     int
}

var (
	// fresh is the strictest stand-in for the session database's pool: transaction mode, and
	// server_lifetime 0, so each server connection serves one transaction and is closed, and a
	// setting one transaction leaves on its session reaches no later one.
	fresh = pool{mode: "transaction", lifetime: 0, size: 20}
	// reusing is transaction mode with one server connection kept for an hour, so every client
	// gets the server session the one before it left, with whatever setting it left on it.
	reusing = pool{mode: "transaction", lifetime: 3600, size: 1}
	// sessionMode is session mode, the control of modeFailure: a client keeps its server session.
	sessionMode = pool{mode: "session", lifetime: 0, size: 20}
)

// modeFailure is what is wrong with the pool dsn names as a stand-in for the session database's
// pool, "" for nothing: a client sets search_path in one statement and reads it in the next, and
// in transaction mode with server_lifetime 0 the next statement gets a server session of its own,
// with the default, where session mode, or a server connection kept, reads the change.
func modeFailure(ctx context.Context, dsn string) string {
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return fmt.Sprintf("the client cannot connect: %v", err)
	}
	defer func() { _ = conn.Close(ctx) }()
	if _, err := conn.Exec(ctx, "SET search_path = pg_catalog"); err != nil {
		return fmt.Sprintf("the client cannot set search_path: %v", err)
	}
	var path string
	if err := conn.QueryRow(ctx, readSearchPath).Scan(&path); err != nil {
		return fmt.Sprintf("the client cannot read search_path: %v", err)
	}
	if path == "pg_catalog" {
		return "the next statement read the search_path the one before it set, so the pool kept the server session from one " +
			"transaction to the next: it is not in transaction mode with server_lifetime 0"
	}
	return ""
}

// leaveSetting has a client of the reusing pool dsn names leave search_path = public on the server
// session, outside any transaction, as an unpinned client of the same login can, and answers what
// is wrong with the leg, "" for nothing: a second client must get the same server backend and read
// the setting the first left, or the leg shows no reuse.
func leaveSetting(ctx context.Context, dsn string) string {
	backend := func(set bool) (int32, string, error) {
		conn, err := pgx.Connect(ctx, dsn)
		if err != nil {
			return 0, "", err
		}
		defer func() { _ = conn.Close(ctx) }()
		if set {
			if _, err := conn.Exec(ctx, "SET search_path = public"); err != nil {
				return 0, "", err
			}
		}
		var pid int32
		var path string
		err = conn.QueryRow(ctx, "SELECT pg_catalog.pg_backend_pid(), pg_catalog.current_setting('search_path')").Scan(&pid, &path)
		return pid, path, err
	}
	first, _, err := backend(true)
	if err != nil {
		return fmt.Sprintf("the first client: %v", err)
	}
	second, path, err := backend(false)
	if err != nil {
		return fmt.Sprintf("the second client: %v", err)
	}
	if second != first || path != "public" {
		return fmt.Sprintf("the second client got backend %d reading search_path %q, after the first got backend %d and set "+
			"public: the pool did not hand the server session on", second, path, first)
	}
	return ""
}

// poolPort names the unix socket a pool listens on, in a directory of the test's own: PgBouncer
// calls it .s.PGSQL.<listen_port>, as Postgres does, and binds no TCP port for it.
const poolPort = "6432"

// poolURL is the URL of database through the pool whose socket is in socketDir, signed in as user
// with password (socketURL).
func poolURL(user, password, database, socketDir string) (string, error) {
	return socketURL(user, password, database, socketDir, poolPort)
}

// socketURL is the URL of database on the server whose unix socket .s.PGSQL.<port> is in socketDir,
// signed in as user with password. url.Values writes a space as `+`, which pgconn keeps as a `+`
// rather than reading it as a space, so each `+` the encoding leaves is spelt %20: a literal `+` is
// %2B by then. A socketDir that holds a comma is refused: pgx reads host= as a comma-separated list
// of hosts, however the comma is encoded, so no URL can name that directory to it.
func socketURL(user, password, database, socketDir, port string) (string, error) {
	if strings.Contains(socketDir, ",") {
		return "", fmt.Errorf("the socket directory %q holds a comma, and pgx splits a URL's host= at each comma into "+
			"hosts of their own, so no client can reach the socket there: run the test with a TMPDIR whose path holds none", socketDir)
	}
	return (&url.URL{
		Scheme: "postgres", User: url.UserPassword(user, password), Path: "/" + database,
		RawQuery: strings.ReplaceAll(url.Values{"host": {socketDir}, "port": {port}, "sslmode": {"disable"}}.Encode(), "+", "%20"),
	}).String(), nil
}

// TestThePoolURLReadsBackToItsSocketDirectory: pgconn reads poolURL back to the directory the
// pool's socket is in, a space and a `+` in its name included, to the pool's port and to the login
// and database it was given, a password with a space and a `+` included.
func TestThePoolURLReadsBackToItsSocketDirectory(t *testing.T) {
	t.Parallel()
	const dir, password = "/tmp/a pool+dir/lg1", "p@ss word+"
	address, err := poolURL("postgres", password, "db", dir)
	if err != nil {
		t.Fatalf("poolURL refused %q: %v", dir, err)
	}
	config, err := pgconn.ParseConfig(address)
	if err != nil {
		t.Fatalf("pgconn cannot read the pool's URL: %v", err)
	}
	if config.Host != dir || fmt.Sprint(config.Port) != poolPort || config.User != "postgres" || config.Password != password || config.Database != "db" {
		t.Fatalf("the pool's URL reads back as host %q port %d user %q password %q database %q; want %q, %s, postgres, %q, db",
			config.Host, config.Port, config.User, config.Password, config.Database, dir, poolPort, password)
	}
}

// TestThePoolURLRefusesASocketDirectoryWithAComma: a socket directory whose path holds a comma is
// refused by a message that names pgx's split of host=, and the split itself is still pgx's: it
// reads the directory, percent-encoded, as more than one host.
func TestThePoolURLRefusesASocketDirectoryWithAComma(t *testing.T) {
	t.Parallel()
	const dir = "/tmp/a,b/lg1"
	if _, err := poolURL("postgres", "pw", "db", dir); err == nil || !strings.Contains(err.Error(), "pgx splits a URL's host= at each comma") {
		t.Fatalf("poolURL(%q) = %v; want a refusal naming pgx's split of host= at a comma", dir, err)
	}
	config, err := pgconn.ParseConfig("postgres:///db?host=" + url.QueryEscape(dir) + "&port=" + poolPort + "&sslmode=disable")
	if err == nil && config.Host == dir {
		t.Fatalf("pgx now reads host=%s as the one directory %q, so the refusal is no longer needed", url.QueryEscape(dir), dir)
	}
}

// refuseRoot is why the test cannot start its servers as the user uid, nil for none: initdb,
// PostgreSQL and PgBouncer each run as a child process of the test, as its own user, so each can make
// its socket in the test's own directories, which are mode 0700, and each stops at a uid of 0
// (PgBouncer says "PgBouncer should not run as root"), so a server would end before it answered a
// connection and say only that.
func refuseRoot(uid int) error {
	if uid == 0 {
		return errors.New("the test runs as root, and PgBouncer refuses to (\"PgBouncer should not run as root\"), as initdb " +
			"and PostgreSQL do, while each runs as a child process of the test, as its own user: run the test as another user")
	}
	return nil
}

// TestThePoolRefusesToRunAsRoot: the servers run as the test's own user, and root is refused by a
// message that names PgBouncer's own refusal.
func TestThePoolRefusesToRunAsRoot(t *testing.T) {
	t.Parallel()
	if err := refuseRoot(1001); err != nil {
		t.Fatalf("refuseRoot(1001) = %v; want none", err)
	}
	if err := refuseRoot(0); err == nil || !strings.Contains(err.Error(), "PgBouncer should not run as root") {
		t.Fatalf("refuseRoot(0) = %v; want a refusal naming PgBouncer's own refusal of root", err)
	}
}

// poolEntry is one [databases] entry of a pool startPool starts: its name, which a client names as
// its database; the server's database it reaches; the login it signs in to the server as, whatever
// login signed in to the pool; and its pool_size, the most server connections it keeps.
type poolEntry struct {
	name, database, user string
	size                 int
}

// poolTarget is the server a pool startPool starts reaches, and who signs in to the pool. host is a
// TCP host, or the directory of the server's unix socket on this machine; port is the server's.
// entries are the pool's [databases] entries, and none is one wildcard entry that serves every
// database of the server under its own name, as the login that signed in to the pool. auth is its
// auth_type and users the logins of its auth_file, each with its password; admins is its
// admin_users, "" for none; lifo writes server_round_robin = 0, PgBouncer's own default, which hands
// out the server connection released last first, so the file names the order a test rests on. ready
// is the database through the pool that startPool waits to open a connection to, as the first of
// users.
type poolTarget struct {
	host    string
	port    uint16
	entries []poolEntry
	auth    string
	users   [][2]string
	admins  string
	lifo    bool
	ready   string
}

// startPool starts pgbouncer, PgBouncer 1.25.2, as a child process of the test (startOwned) in
// front of the server target names, set up as settings says, and answers the directory of the
// pool's unix socket, once a connection through it has opened (poolURL reaches a database through
// it). It is stopped, and waited for, when the test ends.
//
// The pool listens on a unix socket alone, in a directory of the test's own (testtmp.Dir), and on no
// TCP port. A port is the machine's: one the test probed and released for PgBouncer to bind by
// number was taken by another process in between on a shared box (dispatch://INFRA-3904). The
// socket's directory is the test's alone, mode 0700, so no other user's process can bind there
// before PgBouncer does, and PgBouncer runs as the test's own user (refuseRoot), so that it can. It
// reaches a TCP server as the test does, and a unix socket by its directory, which each [databases]
// entry quotes (connValue), since a directory of the test's may hold a space.
//
// Its configuration and its auth_file are files of the test's own, mode 0600, and its command line
// names only the configuration, so no process list holds a password. It runs with LD_LIBRARY_PATH
// naming the lib/ beside its bin/, which holds the libevent and c-ares it loads, which a host may
// lack (//bazel/postgres:pgbouncer).
func startPool(t *testing.T, pgbouncer string, target poolTarget, settings pool) string {
	t.Helper()
	socketDir := testtmp.Dir(t, ".s.PGSQL."+poolPort)
	address, err := poolURL(target.users[0][0], target.users[0][1], target.ready, socketDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := refuseRoot(os.Getuid()); err != nil {
		t.Fatal(err)
	}
	files := t.TempDir()
	host, config, userlist := connValue(target.host), filepath.Join(files, "pgbouncer.ini"), filepath.Join(files, "userlist.txt")
	lines := []string{"[databases]"}
	if len(target.entries) == 0 {
		lines = append(lines, fmt.Sprintf("* = host=%s port=%d", host, target.port))
	}
	for _, entry := range target.entries {
		lines = append(lines, fmt.Sprintf("%s = host=%s port=%d dbname=%s user=%s pool_size=%d",
			entry.name, host, target.port, entry.database, entry.user, entry.size))
	}
	lines = append(lines, "", "[pgbouncer]", "listen_port = "+poolPort, "unix_socket_dir = "+socketDir, "auth_type = "+target.auth,
		"auth_file = "+userlist)
	if target.admins != "" {
		lines = append(lines, "admin_users = "+target.admins)
	}
	lines = append(lines, "pool_mode = "+settings.mode, fmt.Sprintf("server_lifetime = %d", settings.lifetime), "max_client_conn = 500",
		fmt.Sprintf("default_pool_size = %d", settings.size), "max_prepared_statements = 1000")
	if target.lifo {
		lines = append(lines, "server_round_robin = 0")
	}
	quote := func(s string) string { return `"` + strings.ReplaceAll(s, `"`, `""`) + `"` }
	users := make([]string, len(target.users))
	for i, login := range target.users {
		users[i] = quote(login[0]) + " " + quote(login[1]) + "\n"
	}
	for file, text := range map[string]string{config: strings.Join(append(lines, ""), "\n"), userlist: strings.Join(users, "")} {
		if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
			t.Fatalf("write the pool's %s: %v", filepath.Base(file), err)
		}
	}
	cmd := exec.Command(pgbouncer, config)
	libraries := filepath.Join(filepath.Dir(filepath.Dir(pgbouncer)), "lib")
	if inherited := os.Getenv("LD_LIBRARY_PATH"); inherited != "" {
		libraries += string(filepath.ListSeparator) + inherited
	}
	cmd.Env = append(os.Environ(), "LD_LIBRARY_PATH="+libraries)
	awaitConnection(t, startOwned(t, "the pool", syscall.SIGQUIT, cmd), address)
	return socketDir
}

// connValue is value as a value of a PgBouncer connection string: in single quotes, each quote in it
// written twice, since PgBouncer reads an unquoted value up to the next space (cstr_get_value and
// cstr_unquote_value in src/loader.c at pgbouncer_1_25_2).
func connValue(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "''") + "'"
}

// poolInFrontOf starts PgBouncer 1.25.2 (startPool) in front of the server direct names, set up as
// settings says, and answers the URL that reaches direct's database through it. One wildcard
// [databases] entry serves every database on the server under its own name, and the pool's
// auth_file holds the one login direct names, so a login that is no superuser, such as a Legion
// pod's test login, signs in as well as CI's postgres. The pool reaches the server as the test does,
// by its unix socket's directory or its TCP host, with localhost read as 127.0.0.1 (PgBouncer tries
// every address a name resolves to, and a server published on IPv4 alone refuses the connections
// it sends to ::1).
func poolInFrontOf(t *testing.T, pgbouncer, direct string, settings pool) string {
	t.Helper()
	server, err := pgconn.ParseConfig(direct)
	if err != nil {
		t.Fatalf("read the test database's URL: %v", err)
	}
	host := server.Host
	if host == "localhost" {
		host = "127.0.0.1"
	}
	socketDir := startPool(t, pgbouncer, poolTarget{host: host, port: server.Port, auth: "scram-sha-256",
		users: [][2]string{{server.User, server.Password}}, ready: server.Database}, settings)
	address, err := poolURL(server.User, server.Password, server.Database, socketDir)
	if err != nil {
		t.Fatal(err)
	}
	return address
}

// awaitConnection waits until a connection to address opens, asking every 100 ms for at most
// serverReadiness (testwait.Holds), and fails the test with the log of server, which serves it,
// where server exits first or the bound passes.
func awaitConnection(t *testing.T, server *ownedServer, address string) {
	t.Helper()
	var err error
	exited := false
	// The failures stay outside the condition: testwait.Holds, which calls it, is no helper of t,
	// so a failure there would name this file's line rather than the test's.
	answered := testwait.Holds(serverReadiness, 100*time.Millisecond, func() bool {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		var conn *pgx.Conn
		if conn, err = pgx.Connect(ctx, address); err == nil {
			_ = conn.Close(ctx)
			return true
		}
		select {
		case <-server.exited:
			exited = true
			return true
		default:
			return false
		}
	})
	switch {
	case exited:
		t.Fatalf("%s exited (%v) before it answered a connection (%v); its log:\n%s", server.what, server.exit, err, server.output())
	case !answered:
		t.Fatalf("%s answered no connection within %s (%v); its log:\n%s", server.what, serverReadiness, err, server.output())
	}
}

// Every transaction of the package reads search_path as pinnedPath, on a direct connection and
// through PgBouncer 1.25.2 in transaction mode, the pool the pods reach the session database
// through: inTransaction's one whole opening pins search_path = pg_catalog, pg_temp before work.
// TestNoStatementRunsOutsideTheHelper holds every statement to that helper, so this read covers
// each. It runs through two pools: fresh, with server_lifetime 0, the strictest stand-in; and
// reusing, which keeps one server connection, after a client of the same login left search_path =
// public on its session. Its controls run in every run:
//
//   - the same helper without the pin, which must fail on every leg naming what it read: the
//     server's default directly and through fresh, and through reusing the public the first client
//     left;
//   - a client that sets search_path as a startup parameter, which holds on a direct connection
//     and which each pool refuses;
//   - modeFailure, which must find fresh in transaction mode with server_lifetime 0 and a pool in
//     session mode not, so fresh is the pool the leg says it is;
//   - leaveSetting, which must see reusing hand the first client's server session, with its
//     setting, to the second;
//   - and the package's own client, which passes every leg.
//
// The test starts the pools itself from the pinned PgBouncer 1.25.2 that LEGION_TEST_PGBOUNCER
// names in its runfiles (poolInFrontOf), which this package's Bazel targets set. A run outside
// Bazel names none, so there the test skips, saying so, and under GITHUB_ACTIONS=true it fails
// instead (program). The owned-server opening and left-setting proofs use that same rule for their
// servers; the other database tests use LEGION_TEST_PG_DSN.
func TestEveryPoolPinsItsSearchPath(t *testing.T) {
	t.Parallel()
	// The database first: a host with no LEGION_TEST_PG_DSN skips here, as every test that needs
	// a database does. Where there is one and no pinned PgBouncer, the test skips outside CI and
	// fails on GitHub Actions (program).
	direct := testdb.PlainDatabase(t, "legion_ompsessions_pin")
	pgbouncer := program(t, pgbouncerEnv, noPool)
	ctx := context.Background()
	throughFresh, throughReusing := poolInFrontOf(t, pgbouncer, direct, fresh), poolInFrontOf(t, pgbouncer, direct, reusing)

	if failure := modeFailure(ctx, throughFresh); failure != "" {
		t.Fatalf("the fresh pool: %s", failure)
	}
	if failure := modeFailure(ctx, poolInFrontOf(t, pgbouncer, direct, sessionMode)); failure == "" {
		t.Fatal("control: modeFailure found a pool in session mode in transaction mode, so it cannot tell the fresh pool's mode")
	} else {
		t.Logf("control: a pool in session mode: %s", failure)
	}
	if failure := leaveSetting(ctx, throughReusing); failure != "" {
		t.Fatalf("the reusing pool: %s", failure)
	}

	const (
		directly = "direct"
		pooled   = "through the fresh pool"
		reused   = "through the reusing pool, after a client left search_path = public"
	)
	legs := []struct{ name, dsn string }{{directly, direct}, {pooled, throughFresh}, {reused, throughReusing}}
	for _, client := range []struct {
		name   string
		open   func(context.Context, string) (*Conn, error)
		within transaction
		// fails is, by leg, what the check must name in its failure, and a leg it holds
		// nothing for one the client must pass.
		fails map[string]string
	}{
		{"the package's client (ConnectURL, inTransaction)", ConnectURL, pinnedRead, nil},
		{"control: the helper without the pin", ConnectURL, unpinned, map[string]string{
			directly: `transaction reads search_path "\"$user\", public"`,
			pooled:   `transaction reads search_path "\"$user\", public"`,
			reused:   `transaction reads search_path "public"`,
		}},
		{"control: search_path as a startup parameter", startupPinned, unpinned, map[string]string{
			pooled: "unsupported startup parameter: search_path",
			reused: "unsupported startup parameter: search_path",
		}},
	} {
		for _, leg := range legs {
			failure := pinFailure(ctx, leg.dsn, client.open, client.within)
			switch want, fails := client.fails[leg.name]; {
			case !fails && failure != "":
				t.Errorf("%s, %s: %s", client.name, leg.name, failure)
			case fails && !strings.Contains(failure, want):
				t.Errorf("%s, %s: the check found %q, want a failure naming %q", client.name, leg.name, failure, want)
			default:
				t.Logf("%s, %s: %q", client.name, leg.name, failure)
			}
		}
	}
}
