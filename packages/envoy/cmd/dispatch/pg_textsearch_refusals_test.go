//go:build bazel

package main

import (
	"errors"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testtmp"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestABootOnAServerThatCannotLoadPgTextsearchSaysWhatItNeeds(t *testing.T) {
	t.Parallel()
	serverURL := os.Getenv(storetest.DatabaseURLEnv)
	if serverURL == "" {
		t.Fatalf("%s must name the declared Postgres service", storetest.DatabaseURLEnv)
	}
	rel := os.Getenv("DISPATCH_TEST_POSTGRES")
	root := os.Getenv("TEST_SRCDIR")
	if root == "" || !filepath.IsLocal(rel) {
		t.Fatal("DISPATCH_TEST_POSTGRES must name the pinned Postgres binary in TEST_SRCDIR")
	}
	postgres := filepath.Join(root, rel)

	for _, row := range []struct {
		name     string
		database func(*testing.T) string
		sqlstate string
		postgres string
		offered  bool
	}{
		{
			name: "extension files missing",
			database: func(t *testing.T) string {
				path := extensionsWithoutTextsearch(t, postgres)
				return testdb.DatabaseOn(t, serverURL, "template0", "dispatch_no_textsearch",
					"extension_control_path="+strings.ReplaceAll(url.QueryEscape(path), "+", "%20"))
			},
			sqlstate: pgerrcode.FeatureNotSupported,
			postgres: "is not available",
			offered:  false,
		},
		{
			name: "library not preloaded",
			database: func(t *testing.T) string {
				return testdb.DatabaseOn(t, postgresWithoutPreload(t, postgres), "template0", "dispatch_no_preload")
			},
			sqlstate: pgerrcode.RaiseException,
			postgres: "pg_textsearch library not loaded",
			offered:  true,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			databaseURL := row.database(t)
			db, err := pgx.Connect(ctx, databaseURL)
			if err != nil {
				t.Fatalf("connect to the declared PostgreSQL variant: %v", err)
			}
			defer db.Close(ctx)
			var offered bool
			if err := db.QueryRow(ctx, `select exists (select from pg_available_extensions where name = 'pg_textsearch')`).Scan(&offered); err != nil || offered != row.offered {
				t.Fatalf("pg_textsearch offered = %t, %v; want %t", offered, err, row.offered)
			}
			_, err = db.Exec(ctx, `create extension pg_textsearch`)
			var pgErr *pgconn.PgError
			if !errors.As(err, &pgErr) || pgErr.Code != row.sqlstate || !strings.Contains(pgErr.Message, row.postgres) {
				t.Fatalf("the fixture's CREATE EXTENSION returned %v, want SQLSTATE %s and %q", err, row.sqlstate, row.postgres)
			}

			process := startDispatchProcessWith(t, databaseURL, dispatchOptions{})
			process.WaitExit(t, "its boot on a server that cannot load pg_textsearch")
			output := process.Output.String()
			if code := process.Cmd.ProcessState.ExitCode(); code != 1 {
				t.Errorf("the boot exited %d, want 1:\n%s", code, output)
			}
			for _, want := range [...]string{"dispatch: migrate database", "pg_textsearch", "SQLSTATE " + row.sqlstate, row.postgres,
				"shared_preload_libraries", "cloudsql.enable_pg_textsearch"} {
				if !strings.Contains(output, want) {
					t.Errorf("the boot's refusal did not name %q:\n%s", want, output)
				}
			}
			for _, line := range process.logLines(logLine("dispatch: migrate database")) {
				t.Log(line)
			}
			var installed bool
			if err := db.QueryRow(ctx, `select exists (select from pg_extension where extname = 'pg_textsearch')`).Scan(&installed); err != nil || installed {
				t.Fatalf("pg_textsearch installed after refusing = %t, %v; want false", installed, err)
			}
		})
	}
}

func extensionsWithoutTextsearch(t *testing.T, postgres string) string {
	t.Helper()
	source := filepath.Join(filepath.Dir(postgres), "..", "share", "extension")
	files, err := os.ReadDir(source)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	extensions := filepath.Join(dir, "extension")
	if err := os.Mkdir(extensions, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		name := file.Name()
		if !strings.HasPrefix(name, "pg_textsearch") {
			if err := os.Symlink(filepath.Join(source, name), filepath.Join(extensions, name)); err != nil {
				t.Fatal(err)
			}
		}
	}
	return dir
}

func postgresWithoutPreload(t *testing.T, postgres string) string {
	t.Helper()
	data := filepath.Join(t.TempDir(), "data")
	sockets := testtmp.Dir(t, ".s.PGSQL.5432")
	ctx := testwait.Context(t)
	initdb := exec.CommandContext(ctx, filepath.Join(filepath.Dir(postgres), "initdb"),
		"-D", data, "-U", "postgres", "--auth=trust", "--encoding=UTF8", "--locale=C", "--no-sync")
	initdb.Env = []string{"TZ=UTC"}
	if out, err := initdb.CombinedOutput(); err != nil {
		t.Fatalf("init the Postgres without preload: %v\n%s", err, out)
	}
	cmd := exec.Command(postgres, "-D", data, "-p", "5432", "-c", "listen_addresses=",
		"-c", "unix_socket_directories="+sockets, "-c", "shared_preload_libraries=",
		"-c", "dynamic_shared_memory_type=mmap", "-c", "fsync=off", "-c", "max_connections=1255")
	cmd.Env = []string{"TZ=UTC"}
	server := cmdtest.Start(t, "Postgres without preload", cmd)
	t.Cleanup(func() {
		select {
		case <-server.Exited:
		default:
			server.Terminate(t)
			server.WaitExit(t, "SIGTERM")
		}
		if !server.Cmd.ProcessState.Success() {
			t.Errorf("Postgres without preload exited with %v:\n%s", server.Cmd.ProcessState, server.Output)
		}
	})
	dsn := url.URL{
		Scheme:   "postgres",
		User:     url.User("postgres"),
		Path:     "/postgres",
		RawQuery: "host=" + strings.ReplaceAll(url.QueryEscape(sockets), "+", "%20"),
	}
	serverURL := testdb.WithConnectDeadline(t, dsn.String())
	testwait.Until(t, "Postgres without preload to accept a connection", func() (error, bool) {
		select {
		case <-server.Exited:
			t.Fatalf("Postgres without preload exited before it accepted a connection:\n%s", server.Output)
		default:
		}
		conn, err := pgx.Connect(ctx, serverURL)
		if err != nil {
			return err, false
		}
		return conn.Close(ctx), true
	})
	return serverURL
}
