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

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	postgres16Env = "LEGION_TEST_POSTGRES16"
	postgres18Env = "LEGION_TEST_POSTGRES18"
	pgbouncerEnv  = "LEGION_TEST_PGBOUNCER"
)

const serverReadiness = 60 * time.Second

const noPool = "the pooled leg cannot start the PgBouncer it runs through. The session database's " +
	"pods reach it through a PgBouncer pool in transaction mode, which refuses search_path as a startup parameter and " +
	"gives a server connection, with the session settings another client left on it, to the next client, so a pin a " +
	"direct connection alone holds would pass here and fail there. Run the test as ompsessions_test, this package's Bazel " +
	"target, which names PgBouncer 1.25.2 in its runfiles: it starts the pool itself."

func program(t *testing.T, env, why string) string {
	t.Helper()
	rel := os.Getenv(env)
	if rel == "" {
		if os.Getenv("TEST_SRCDIR") != "" || os.Getenv("GITHUB_ACTIONS") == "true" {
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

type ownedServer struct {
	what, log string
	exited    chan struct{}
	exit      error
}

func (s *ownedServer) output() string {
	out, err := os.ReadFile(s.log)
	if err != nil {
		return fmt.Sprintf("(its log %s cannot be read: %v)", s.log, err)
	}
	return string(out)
}

func startOwned(t *testing.T, what string, stop syscall.Signal, cmd *exec.Cmd) *ownedServer {
	t.Helper()
	server := &ownedServer{what: what, log: filepath.Join(t.TempDir(), "output.log"), exited: make(chan struct{})}
	out, err := os.OpenFile(server.log, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		t.Fatalf("make the log of %s: %v", what, err)
	}
	cmd.Stdout, cmd.Stderr = out, out
	err = startChild(cmd, stop)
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

const pinnedPath = "pg_catalog, pg_temp"

type transaction func(ctx context.Context, conn *Conn, readOnly bool) (string, error)

const readSearchPath = "SELECT pg_catalog.current_setting('search_path')"

func pinnedRead(ctx context.Context, conn *Conn, readOnly bool) (path string, err error) {
	err = inTransaction(ctx, conn, readOnly, func(p pinned) error {
		return p.queryRow(ctx, readSearchPath).Scan(&path)
	})
	return path, err
}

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

func startupPinned(ctx context.Context, dsn string) (*Conn, error) {
	config, err := pgx.ParseConfig(dsn)
	if err != nil {
		return nil, err
	}
	config.RuntimeParams["search_path"] = pinnedPath
	conn, err := pg.DialSessionStore(ctx, config, nil)
	if err != nil {
		return nil, err
	}
	return &Conn{c: conn}, nil
}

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

type pool struct {
	mode     string
	lifetime int
	size     int
}

var (
	fresh       = pool{mode: "transaction", lifetime: 0, size: 20}
	reusing     = pool{mode: "transaction", lifetime: 3600, size: 1}
	sessionMode = pool{mode: "session", lifetime: 0, size: 20}
)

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

const poolPort = "6432"

func poolURL(user, password, database, socketDir string) (string, error) {
	return socketURL(user, password, database, socketDir, poolPort)
}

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

type poolEntry struct {
	name, database, user string
	size                 int
}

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

func connValue(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "''") + "'"
}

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

func awaitConnection(t *testing.T, server *ownedServer, address string) {
	t.Helper()
	deadline := time.Now().Add(serverReadiness)
	for {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		conn, err := pgx.Connect(ctx, address)
		if err == nil {
			_ = conn.Close(ctx)
			cancel()
			return
		}
		cancel()
		select {
		case <-server.exited:
			t.Fatalf("%s exited (%v) before it answered a connection (%v); its log:\n%s", server.what, server.exit, err, server.output())
		default:
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s answered no connection within %s (%v); its log:\n%s", server.what, serverReadiness, err, server.output())
		}
		time.Sleep(100 * time.Millisecond)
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
// names in its runfiles (poolInFrontOf). Under Bazel, the target must also give the test the URL of
// its PostgreSQL service in LEGION_TEST_PG_DSN. A missing input fails the Bazel test rather than
// letting a skipped test be cached as a pass.
func TestEveryPoolPinsItsSearchPath(t *testing.T) {
	t.Parallel()
	testdb.RequireUnderBazel(t)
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
		fails  map[string]string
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
