//go:build bazel

package main

import (
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cmdtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testpg/testdb"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testtmp"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const ownedSuperuser = "postgres"

type ownedPostgres struct {
	binary, data, sockets string
	server                *cmdtest.Process
}

func initOwnedPostgres(t *testing.T, binaryEnv string) *ownedPostgres {
	t.Helper()
	rel, root := os.Getenv(binaryEnv), os.Getenv("TEST_SRCDIR")
	if root == "" || rel == "" || !filepath.IsLocal(rel) {
		t.Fatalf("%s must name the pinned Postgres binary in TEST_SRCDIR", binaryEnv)
	}
	p := &ownedPostgres{binary: filepath.Join(root, rel), data: filepath.Join(t.TempDir(), "data"), sockets: testtmp.Dir(t, ".s.PGSQL.5432")}
	initdb := exec.CommandContext(testwait.Context(t), filepath.Join(filepath.Dir(p.binary), "initdb"),
		"-D", p.data, "-U", ownedSuperuser, "--auth=trust", "--encoding=UTF8", "--locale=C", "--no-sync")
	initdb.Env = []string{"TZ=UTC"}
	if out, err := initdb.CombinedOutput(); err != nil {
		t.Fatalf("init the test's own Postgres: %v\n%s", err, out)
	}
	return p
}

func (p *ownedPostgres) start(t *testing.T, preload string) {
	t.Helper()
	cmd := exec.Command(p.binary, "-D", p.data, "-p", "5432", "-c", "listen_addresses=",
		"-c", "unix_socket_directories="+p.sockets, "-c", "shared_preload_libraries="+preload,
		"-c", "pg_textsearch.compress_segments=off",
		"-c", "dynamic_shared_memory_type=mmap", "-c", "fsync=off", "-c", "max_connections=1255")
	cmd.Env = []string{"TZ=UTC"}
	server := cmdtest.Start(t, "the test's own Postgres", cmd)
	p.server = server
	t.Cleanup(func() {
		select {
		case <-server.Exited:
		default:
			p.stop(t)
		}
		if !server.Cmd.ProcessState.Success() {
			t.Errorf("the test's own Postgres exited with %v:\n%s", server.Cmd.ProcessState, server.Output)
		}
	})
	ctx := testwait.Context(t)
	testwait.Until(t, "the test's own Postgres to accept a connection", func() (error, bool) {
		select {
		case <-server.Exited:
			t.Fatalf("the test's own Postgres exited before it accepted a connection:\n%s", server.Output)
		default:
		}
		conn, err := pgx.Connect(ctx, p.url(t, ownedSuperuser, "postgres"))
		if err != nil {
			return err, false
		}
		return conn.Close(ctx), true
	})
	p.exec(t, "postgres", `do $$ begin
		if not exists (select from pg_roles where rolname = 'dispatch_app') then
			create role dispatch_app nologin noinherit nobypassrls;
			create role dispatch_open nologin noinherit nobypassrls;
			create role dispatch_row_limited nologin;
		end if;
	end $$`)
}

func (p *ownedPostgres) stop(t *testing.T) {
	t.Helper()
	if err := p.server.Cmd.Process.Signal(syscall.SIGINT); err != nil {
		t.Fatalf("stop the test's own Postgres: %v", err)
	}
	p.server.WaitExit(t, "SIGINT")
}

func (p *ownedPostgres) url(t *testing.T, login, database string) string {
	t.Helper()
	dsn := url.URL{Scheme: "postgres", User: url.User(login), Path: "/" + database,
		RawQuery: "host=" + strings.ReplaceAll(url.QueryEscape(p.sockets), "+", "%20")}
	return testdb.WithConnectDeadline(t, dsn.String())
}

func (p *ownedPostgres) exec(t *testing.T, database string, statements ...string) {
	t.Helper()
	ctx := testwait.Context(t)
	conn, err := pgx.Connect(ctx, p.url(t, ownedSuperuser, database))
	if err != nil {
		t.Fatalf("connect to %s on the test's own Postgres: %v", database, err)
	}
	defer conn.Close(ctx)
	for _, statement := range statements {
		if _, err := conn.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
}

func (p *ownedPostgres) dispatchDatabase(t *testing.T, login string) string {
	t.Helper()
	database := "dispatch_of_" + login
	if login != ownedSuperuser {
		p.exec(t, "postgres", "create role "+login+" login", "grant dispatch_app, dispatch_open to "+login+" with set true, inherit false",
			"do $$ begin create role dispatch_reader nologin; exception when duplicate_object or unique_violation then null; end $$")
	}
	p.exec(t, "postgres", "create database "+database+" owner "+login+" template template0")
	p.exec(t, database, "create extension vector")
	return p.url(t, login, database)
}

func (p *ownedPostgres) copy(t *testing.T) *ownedPostgres {
	t.Helper()
	made := &ownedPostgres{binary: p.binary, data: filepath.Join(t.TempDir(), "data"), sockets: testtmp.Dir(t, ".s.PGSQL.5432")}
	if out, err := exec.CommandContext(testwait.Context(t), "cp", "-a", p.data, made.data).CombinedOutput(); err != nil {
		t.Fatalf("copy the stopped server's data: %v\n%s", err, out)
	}
	return made
}
