package main

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg/testdb"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

const debianPrograms = "/usr/lib/postgresql/18/bin"

type server struct {
	dir, dsn, log string
	program       *exec.Cmd
	ended         chan struct{}
}

var servers struct {
	sync.Mutex
	dir     string
	stores  *server
	idle    []*server
	started []*server
}

func postgresProgram(t *testing.T, name string) string {
	t.Helper()
	if path, err := exec.LookPath(name); err == nil {
		return path
	}
	path := filepath.Join(debianPrograms, name)
	if _, err := os.Stat(path); err != nil {
		testdb.RequireUnderBazel(t)
		t.Skipf("no %s of PostgreSQL 18 on PATH or in %s", name, debianPrograms)
	}
	return path
}

func startServer(t *testing.T) *server {
	t.Helper()
	initdb, postgres := postgresProgram(t, "initdb"), postgresProgram(t, "postgres")
	if servers.dir == "" {
		dir, err := os.MkdirTemp("", "store-check-")
		if err != nil {
			t.Fatal(err)
		}
		servers.dir = dir
		output, err := exec.Command(initdb, "-D", filepath.Join(dir, "base"), "-U", "postgres", "-A", "trust", "-E", "UTF8", "--locale=C", "--no-sync").CombinedOutput()
		if err != nil {
			t.Fatalf("initdb: %v\n%s", err, output)
		}
	}
	dir, err := os.MkdirTemp(servers.dir, "server-")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.CopyFS(dir, os.DirFS(filepath.Join(servers.dir, "base"))); err != nil {
		t.Fatal(err)
	}
	for range 5 {
		if s := serverOn(t, postgres, dir, freePort(t)); s != nil {
			servers.started = append(servers.started, s)
			return s
		}
	}
	said, _ := os.ReadFile(filepath.Join(dir, "server.log"))
	t.Fatalf("PostgreSQL did not start on any of five ports:\n%s", said)
	return nil
}

func freePort(t *testing.T) int {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()
	return listener.Addr().(*net.TCPAddr).Port
}

func serverOn(t *testing.T, postgres, dir string, port int) *server {
	t.Helper()
	s := &server{dir: dir, log: filepath.Join(dir, "server.log"), dsn: fmt.Sprintf("postgres://postgres@127.0.0.1:%d/postgres?sslmode=disable", port), ended: make(chan struct{})}
	s.program = exec.Command(postgres, "-D", dir, "-c", "listen_addresses=127.0.0.1", "-c", "port="+strconv.Itoa(port), "-c", "unix_socket_directories=",
		"-c", "fsync=off", "-c", "synchronous_commit=off", "-c", "full_page_writes=off", "-c", "shared_buffers=32MB", "-c", "max_connections=200")
	log, err := os.OpenFile(s.log, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	s.program.Stderr = log
	err = s.program.Start()
	_ = log.Close()
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		defer close(s.ended)
		_ = s.program.Wait()
	}()
	answers := func() bool {
		select {
		case <-s.ended:
			return true
		default:
		}
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		conn, err := pgx.Connect(ctx, s.dsn)
		return err == nil && conn.Close(ctx) == nil
	}
	testwait.Eventually(t, "PostgreSQL to answer or to end", answers)
	select {
	case <-s.ended:
		return nil
	default:
		return s
	}
}

func storesServer(t *testing.T) *server {
	t.Helper()
	servers.Lock()
	defer servers.Unlock()
	if servers.stores == nil {
		stores := startServer(t)
		if err := stores.execute("postgres", "create role "+storeOwner+" login nosuperuser"); err != nil {
			t.Fatal(err)
		}
		servers.stores = stores
	}
	return servers.stores
}

func serverOfItsOwn(t *testing.T) *server {
	t.Helper()
	servers.Lock()
	defer servers.Unlock()
	return startServer(t)
}

func scratchServer(t *testing.T) *server {
	t.Helper()
	servers.Lock()
	defer servers.Unlock()
	var s *server
	if last := len(servers.idle) - 1; last >= 0 {
		s, servers.idle = servers.idle[last], servers.idle[:last]
	} else {
		s = startServer(t)
	}
	t.Cleanup(func() {
		if left := s.databases(t); !slices.Equal(left, []string{"postgres", "template0", "template1"}) {
			t.Errorf("the scratch server is no longer fresh: it holds %q", left)
			return
		}
		servers.Lock()
		defer servers.Unlock()
		servers.idle = append(servers.idle, s)
	})
	return s
}

func (s *server) restart(t *testing.T) {
	t.Helper()
	port, err := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(s.dsn, "postgres://postgres@127.0.0.1:"), "/postgres?sslmode=disable"))
	if err != nil {
		t.Fatal(err)
	}
	_ = s.program.Process.Signal(syscall.SIGINT)
	<-s.ended
	next := serverOn(t, postgresProgram(t, "postgres"), s.dir, port)
	if next == nil {
		t.Fatal("PostgreSQL did not start again on its port")
	}
	s.program, s.ended = next.program, next.ended
}

func (s *server) on(database string, use func(context.Context, *pgx.Conn) error) error {
	ctx := context.Background()
	config, err := pgx.ParseConfig(s.dsn)
	if err != nil {
		return err
	}
	config.Database = database
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close(ctx) }()
	return use(ctx, conn)
}

func (s *server) address(database string) string {
	return strings.Replace(s.dsn, "/postgres?", "/"+database+"?", 1)
}

func (s *server) execute(database, sql string) error {
	return s.on(database, func(ctx context.Context, conn *pgx.Conn) error {
		_, err := conn.PgConn().Exec(ctx, sql).ReadAll()
		return err
	})
}

func (s *server) written(t *testing.T) (state string) {
	t.Helper()
	if err := s.on("postgres", func(ctx context.Context, conn *pgx.Conn) error {
		return conn.QueryRow(ctx, `select concat_ws(' | ', (select string_agg(datname, ' ' order by datname) from pg_database),
			(select string_agg(rolname, ' ' order by rolname) from pg_roles), pg_snapshot_xmax(pg_current_snapshot()))`).Scan(&state)
	}); err != nil {
		t.Fatal(err)
	}
	return state
}

func (s *server) databases(t *testing.T) (names []string) {
	t.Helper()
	if err := s.on("postgres", func(ctx context.Context, conn *pgx.Conn) error {
		rows, err := conn.Query(ctx, `select datname::text from pg_database order by datname collate "C"`)
		if err != nil {
			return err
		}
		names, err = pgx.CollectRows(rows, pgx.RowTo[string])
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return names
}

func (s *server) roles(t *testing.T) (names []string) {
	t.Helper()
	if err := s.on("postgres", func(ctx context.Context, conn *pgx.Conn) error {
		rows, err := conn.Query(ctx, `select rolname::text from pg_roles where rolname <> 'postgres' and rolname not like 'pg\_%'`)
		if err != nil {
			return err
		}
		names, err = pgx.CollectRows(rows, pgx.RowTo[string])
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return names
}

func stopServers() {
	for _, s := range servers.started {
		_ = s.program.Process.Signal(syscall.SIGQUIT)
		<-s.ended
	}
	_ = os.RemoveAll(servers.dir)
}
