//go:build control_programs

package ompsessions

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/controlonly/lifecycle"
	"github.com/sjawhar/envoy/testservicetiming"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
)

// The control targets of the pinned PostgreSQL 16 and PgBouncer: the repair's start code of
// ompsessions (searchpath_test.go's findPinned, startPool, socketURL, startProcess and
// awaitConnection, and the PostgreSQL start of left_test.go's startLeftServers) and its
// assertions (the pinned servers' --version rows, postgresVersion, pgBouncerVersion), under
// control* names in a source set of their own. The existing ompsessions_test, its Docker starts
// and its cases are neither compiled here nor changed. Each process records its start, readiness,
// use and its Wait's return (packages/envoy/controlonly/lifecycle), which the stop checker reads.

const (
	controlPostgres16Env = "OMPSESSIONS_TEST_POSTGRES16"
	controlPgBouncerEnv  = "OMPSESSIONS_TEST_PGBOUNCER"
	controlReadiness     = 60 * time.Second
	controlStop          = 30 * time.Second
)

// controlPrograms is the pinned servers in the test's runfiles: PostgreSQL 16's initdb and
// postgres, PgBouncer's pgbouncer, and the directory of the libraries pgbouncer loads.
type controlPrograms struct {
	initdb, postgres, pgbouncer, lib string
}

// controlPinned is the repair's findPinned, failing the test where its skip outside CI would
// hide a control, followed by the repair's version rows: each program in the runfiles is the
// pinned release, PostgreSQL 16.16 and PgBouncer 1.25.2.
func controlPinned(t *testing.T) controlPrograms {
	t.Helper()
	root := cmp.Or(os.Getenv("RUNFILES_DIR"), os.Getenv("TEST_SRCDIR"))
	var errs []error
	executable := func(name, path string) string {
		info, err := os.Stat(path)
		switch {
		case err != nil:
			errs = append(errs, fmt.Errorf("%s: %w", name, err))
			return ""
		case !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0:
			errs = append(errs, fmt.Errorf("%s: %s is not an executable file", name, path))
			return ""
		}
		return path
	}
	inRunfiles := func(name, env string) string {
		rel := os.Getenv(env)
		switch {
		case rel == "":
			errs = append(errs, fmt.Errorf("%s: %s names no runfiles path", name, env))
			return ""
		case root == "":
			errs = append(errs, fmt.Errorf("%s: %s names %s, and neither RUNFILES_DIR nor TEST_SRCDIR is set", name, env, rel))
			return ""
		}
		return executable(name, filepath.Join(root, filepath.FromSlash(rel)))
	}
	var programs controlPrograms
	if programs.postgres = inRunfiles("PostgreSQL 16's postgres", controlPostgres16Env); programs.postgres != "" {
		programs.initdb = executable("PostgreSQL 16's initdb", filepath.Join(filepath.Dir(programs.postgres), "initdb"))
	}
	if programs.pgbouncer = inRunfiles("PgBouncer", controlPgBouncerEnv); programs.pgbouncer != "" {
		programs.lib = filepath.Join(filepath.Dir(filepath.Dir(programs.pgbouncer)), "lib")
		if info, err := os.Stat(programs.lib); err != nil || !info.IsDir() {
			errs = append(errs, fmt.Errorf("PgBouncer's libraries: %s is no directory (%v)", programs.lib, err))
		}
	}
	if err := errors.Join(errs...); err != nil {
		t.Fatalf("the pinned servers are not in the test's runfiles:\n%v", err)
	}
	for _, program := range []struct {
		what, path string
		env        []string
		want       string
	}{
		{"PostgreSQL 16's postgres", programs.postgres, nil, "postgres (PostgreSQL) 16.16\n"},
		{"PostgreSQL 16's initdb", programs.initdb, nil, "initdb (PostgreSQL) 16.16\n"},
		{"PgBouncer", programs.pgbouncer, []string{"LD_LIBRARY_PATH=" + programs.lib}, "PgBouncer 1.25.2\n"},
	} {
		version := exec.Command(program.path, "--version")
		version.Env = append(os.Environ(), program.env...)
		out, err := version.CombinedOutput()
		if err != nil || !strings.HasPrefix(string(out), program.want) {
			t.Errorf("%s --version (%s) = %v, %q; want it to begin %q", program.what, program.path, err, out, program.want)
		}
	}
	if os.Geteuid() == 0 {
		t.Fatal("initdb, postgres and PgBouncer refuse to run as root; run the control as another user")
	}
	return programs
}

// controlSocketURL is the repair's socketURL: database on the server whose unix socket
// .s.PGSQL.<port> is in socketDir, signed in as user with password.
func controlSocketURL(t *testing.T, user, password, database, socketDir, port string) string {
	t.Helper()
	if strings.Contains(socketDir, ",") {
		t.Fatalf("the socket directory %q holds a comma, which pgx splits a host= at", socketDir)
	}
	return (&url.URL{
		Scheme: "postgres", User: url.UserPassword(user, password), Path: "/" + database,
		RawQuery: strings.ReplaceAll(url.Values{"host": {socketDir}, "port": {port}, "sslmode": {"disable"}}.Encode(), "+", "%20"),
	}).String()
}

// controlProcess is the repair's serverProcess, with the endpoint its lifecycle records name.
type controlProcess struct {
	what, output, service, endpoint string
	pid                             int
	began, started                  time.Time
	exited                          chan struct{}
	exit                            error
}

func (p *controlProcess) wrote() string {
	out, err := os.ReadFile(p.output)
	if err != nil {
		return fmt.Sprintf("(its output %s cannot be read: %v)", p.output, err)
	}
	return string(out)
}

// controlStart is the repair's startProcess: program as a child of the test process, its output
// in a file of the test's own, stopped when the test ends with its own shutdown signal and a wait
// of up to controlStop. After its Wait returns nil it records "wait" and keeps the output.
func controlStart(t *testing.T, what, service, endpoint string, began time.Time, stop os.Signal, env []string, program string, args ...string) *controlProcess {
	t.Helper()
	p := &controlProcess{what: what, output: filepath.Join(t.TempDir(), "output.log"), service: service, endpoint: endpoint,
		began: began, exited: make(chan struct{})}
	output, err := os.Create(p.output)
	if err != nil {
		t.Fatal(err)
	}
	server := exec.Command(program, args...)
	server.Env = append(os.Environ(), env...)
	server.Stdout, server.Stderr = output, output
	if err := server.Start(); err != nil {
		_ = output.Close()
		t.Fatalf("start %s (%s): %v", what, program, err)
	}
	p.started, p.pid = time.Now(), server.Process.Pid
	lifecycle.Record(t, "start", service, p.pid, endpoint, program)
	go func() {
		p.exit = server.Wait()
		close(p.exited)
	}()
	t.Cleanup(func() {
		defer func() { _ = output.Close() }()
		if service == "postgres" {
			if err := server.Process.Signal(syscall.Signal(0)); err != nil {
				t.Errorf("observe %s pid %d before leaving it running: %v", what, p.pid, err)
				return
			}
			lifecycle.Record(t, "left-running", service, p.pid, endpoint, "Signal(0) succeeded; shutdown and waiting for exit skipped")
			return
		}
		if err := server.Process.Signal(stop); err != nil && !errors.Is(err, os.ErrProcessDone) {
			t.Errorf("send %s %v: %v", what, stop, err)
		}
		select {
		case <-p.exited:
		case <-time.After(controlStop):
			_ = server.Process.Kill()
			<-p.exited
			t.Errorf("%s had not exited %s after %v, so it was killed", what, controlStop, stop)
			return
		}
		if p.exit != nil {
			t.Errorf("%s exited with %v", what, p.exit)
			return
		}
		lifecycle.Record(t, "wait", service, p.pid, endpoint, "exec.Cmd.Wait returned nil after "+stop.String())
		text, err := os.ReadFile(p.output)
		if err != nil {
			t.Errorf("read what %s wrote: %v", what, err)
			return
		}
		lifecycle.Log(t, service, p.pid, text)
	})
	return p
}

// controlAwait is the repair's awaitConnection: it waits for a connection to address, for at
// most controlReadiness, failing where the process exits first, and at that first connection
// appends the start's timing pair (testservicetiming.Process) and records "ready".
func controlAwait(t *testing.T, p *controlProcess, address string) {
	t.Helper()
	deadline := time.Now().Add(controlReadiness)
	for {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		conn, err := pgx.Connect(ctx, address)
		if err == nil {
			ready := time.Now()
			_ = conn.Close(ctx)
			cancel()
			if err := testservicetiming.Process(p.service, p.pid, p.began, p.started, ready, testservicetiming.Server(p.endpoint)); err != nil {
				t.Fatalf("%s answered a connection, and its start was not timed: %v", p.what, err)
			}
			lifecycle.Record(t, "ready", p.service, p.pid, p.endpoint, "first connection")
			return
		}
		cancel()
		select {
		case <-p.exited:
			t.Fatalf("%s exited (%v) before it answered a connection (%v); it wrote:\n%s", p.what, p.exit, err, p.wrote())
		default:
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s answered no connection within %s (%v); it wrote:\n%s", p.what, controlReadiness, err, p.wrote())
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// controlPostgres is the PostgreSQL start of the repair's startLeftServers: initdb into a
// directory of the test's own, then postgres on a unix socket in a directory of the test's own
// (testtmp.Dir) and on no TCP address. It checks the running server's version, as the repair's
// postgresVersion does and, past it, that the server is the pinned 16.16, and answers the socket
// directory a pool reaches it through.
func controlPostgres(t *testing.T, programs controlPrograms) string {
	t.Helper()
	began := time.Now()
	dir := testtmp.Dir(t, ".s.PGSQL.5432")
	address := controlSocketURL(t, "postgres", "", "postgres", dir, "5432")
	data := filepath.Join(t.TempDir(), "data")
	if out, err := exec.Command(programs.initdb, "--pgdata="+data, "--username=postgres", "--auth=trust", "--encoding=UTF8",
		"--locale=en_US.utf8", "--no-sync").CombinedOutput(); err != nil {
		t.Fatalf("initdb of PostgreSQL 16 (%s): %v\n%s", programs.initdb, err, out)
	}
	p := controlStart(t, "PostgreSQL 16", "postgres", net.JoinHostPort(dir, "5432"), began, syscall.SIGINT, nil, programs.postgres,
		"-D", data, "-c", "listen_addresses=", "-c", "unix_socket_directories="+dir,
		"-c", "log_directory="+filepath.Join(dir, "log"),
		"-c", "log_destination=jsonlog", "-c", "logging_collector=on", "-c", "log_filename=server.log",
		"-c", "log_rotation_age=0", "-c", "log_rotation_size=0", "-c", "log_min_duration_statement=0", "-c", "log_min_error_statement=error")
	controlAwait(t, p, address)
	conn, err := pgx.Connect(context.Background(), address)
	if err != nil {
		t.Fatalf("connect to PostgreSQL 16: %v", err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	var version string
	var number int
	if err := conn.QueryRow(context.Background(), "SELECT current_setting('server_version'), current_setting('server_version_num')::int").
		Scan(&version, &number); err != nil {
		t.Fatal(err)
	}
	if number < 160004 {
		t.Fatalf("the server is PostgreSQL %s, older than 16.4, the first 16 release with restrict_nonsystem_relation_kind", version)
	}
	if number != 160016 {
		t.Fatalf("the server started from the runfiles answers server_version_num %d (%s), want the pinned 16.16", number, version)
	}
	lifecycle.Record(t, "used", "postgres", p.pid, p.endpoint, "server_version "+strings.Fields(version)[0])
	return dir
}

// PostgreSQL 16 starts from the pinned archive in the runfiles, takes a connection through the
// process the test started, and is gone when the test ends.
func TestControlPostgres16(t *testing.T) {
	controlPostgres(t, controlPinned(t))
}

// PgBouncer 1.25.2 starts from the pinned archive, with its lib/ in LD_LIBRARY_PATH, in front of
// a PostgreSQL 16 the target itself starts, as the repair's startLeftServers puts it in front of
// its server: transaction mode, one trusted login and its admin console. The test reaches the
// backend through the pool and reads SHOW VERSION on the console (the repair's pgBouncerVersion).
func TestControlPgBouncer(t *testing.T) {
	programs := controlPinned(t)
	backend := controlPostgres(t, programs)
	began := time.Now()
	dir := testtmp.Dir(t, ".s.PGSQL.6432")
	address := controlSocketURL(t, "postgres", "", "postgres", dir, "6432")
	files := t.TempDir()
	userlist, ini := filepath.Join(files, "userlist.txt"), filepath.Join(files, "pgbouncer.ini")
	if err := os.WriteFile(userlist, []byte(`"postgres" ""`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	lines := []string{
		"[databases]",
		"* = host=" + backend + " port=5432",
		"",
		"[pgbouncer]",
		"listen_port = 6432",
		"unix_socket_dir = " + dir,
		"auth_type = trust",
		"auth_file = " + userlist,
		"admin_users = postgres",
		"pool_mode = transaction",
		"server_lifetime = 3600",
		"max_client_conn = 500",
		"default_pool_size = 1",
		"max_prepared_statements = 1000",
		"server_round_robin = 0",
		"",
	}
	if err := os.WriteFile(ini, []byte(strings.Join(lines, "\n")), 0o600); err != nil {
		t.Fatal(err)
	}
	libraries := programs.lib
	if inherited := os.Getenv("LD_LIBRARY_PATH"); inherited != "" {
		libraries += string(os.PathListSeparator) + inherited
	}
	// SIGQUIT is PgBouncer's immediate shutdown; SIGINT and SIGTERM wait on its clients.
	p := controlStart(t, "the pool", "pgbouncer", net.JoinHostPort(dir, "6432"), began, syscall.SIGQUIT,
		[]string{"LD_LIBRARY_PATH=" + libraries}, programs.pgbouncer, ini)
	controlAwait(t, p, address)
	conn, err := pgx.Connect(context.Background(), address)
	if err != nil {
		t.Fatalf("connect through the pool: %v", err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	var number int
	if err := conn.QueryRow(context.Background(), "select current_setting('server_version_num')::int").Scan(&number); err != nil || number != 160016 {
		t.Fatalf("through the pool the backend answers server_version_num %d (%v), want the target's own PostgreSQL 16.16", number, err)
	}
	console, err := pgx.Connect(context.Background(), controlSocketURL(t, "postgres", "", "pgbouncer", dir, "6432"))
	if err != nil {
		t.Fatalf("connect to PgBouncer's admin console: %v", err)
	}
	defer func() { _ = console.Close(context.Background()) }()
	var answer string
	if err := console.QueryRow(context.Background(), "SHOW VERSION", pgx.QueryExecModeSimpleProtocol).Scan(&answer); err != nil {
		t.Fatalf("SHOW VERSION on PgBouncer's admin console: %v", err)
	}
	if answer != "PgBouncer 1.25.2" {
		t.Fatalf("PgBouncer's admin console answered SHOW VERSION with %q, want PgBouncer 1.25.2", answer)
	}
	lifecycle.Record(t, "used", "pgbouncer", p.pid, p.endpoint, "queried the backend through the pool; "+answer)
}
