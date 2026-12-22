package main

import (
	"context"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testtmp"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A real boot creates pg_textsearch rather than inheriting it, and a second boot keeps it.
// DISPATCH_TEST_DATABASE_URL needs a PostgreSQL 18 superuser, pgvector and pg_textsearch preloaded.
func TestABootCreatesPgTextsearchInADatabaseMadeFromTemplate0(t *testing.T) {
	t.Parallel()
	serverURL := strings.TrimSpace(os.Getenv(storetest.DatabaseURLEnv))
	if serverURL == "" {
		testdb.SkipOutsideCI(t, "%s is not set", storetest.DatabaseURLEnv)
	}
	ctx := t.Context()
	admin, err := pgx.Connect(ctx, testdb.WithConnectDeadline(t, serverURL))
	if err != nil {
		t.Fatalf("connect to the test server to read its login: %v", err)
	}
	defer admin.Close(context.Background())
	var login string
	var superuser bool
	if err := admin.QueryRow(ctx, `select current_user, current_setting('is_superuser')::boolean`).Scan(&login, &superuser); err != nil {
		t.Fatalf("read whether the test server's login is a superuser: %v", err)
	}
	admin.Close(context.Background())
	if !superuser {
		testdb.SkipOutsideCI(t, "%s login %q is not a superuser: pg_textsearch is not trusted, so creating it in a template0 database needs a superuser", storetest.DatabaseURLEnv, login)
	}

	databaseURL := testdb.DatabaseOn(t, serverURL, "template0", "dispatch_textsearch_boot")
	database, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		t.Fatalf("connect to the database made from template0: %v", err)
	}
	t.Cleanup(func() { database.Close(context.Background()) })
	var inherited bool
	if err := database.QueryRow(ctx, `select exists (select from pg_extension where extname = 'pg_textsearch')`).Scan(&inherited); err != nil {
		t.Fatalf("read pg_textsearch before the first boot: %v", err)
	}
	if inherited {
		t.Fatal("the database made from template0 already holds pg_textsearch, so a boot cannot prove the migration creates it")
	}
	t.Log("before the first boot: pg_extension holds no pg_textsearch")

	const migrationVersion = 20261208053027
	readAfterBoot := func(when string) string {
		t.Helper()
		var installed, offered string
		var recorded int64
		if err := database.QueryRow(ctx, `select
			(select extversion from pg_extension where extname = 'pg_textsearch'),
			(select default_version from pg_available_extensions where name = 'pg_textsearch'),
			(select version from schema_migrations where version = $1)`, int64(migrationVersion)).Scan(&installed, &offered, &recorded); err != nil {
			t.Fatalf("%s: read pg_textsearch and its migration row: %v", when, err)
		}
		if installed != offered {
			t.Fatalf("%s: pg_textsearch extversion = %q, want the server's default_version %q", when, installed, offered)
		}
		if recorded != migrationVersion {
			t.Fatalf("%s: schema_migrations version = %d, want %d", when, recorded, migrationVersion)
		}
		t.Logf("%s: pg_textsearch extversion=%s default_version=%s; schema_migrations version=%d", when, installed, offered, recorded)
		return installed
	}

	options := dispatchOptions{Binary: cmdtest.Build(t, "envoy-dispatch", serverTag)}
	first := startDispatchProcessWith(t, databaseURL, options)
	first.waitHealthy(t)
	installed := readAfterBoot("first boot")
	first.Terminate(t)
	first.WaitExit(t, "SIGTERM before the second boot")

	second := startDispatchProcessWith(t, databaseURL, options)
	second.waitHealthy(t)
	if again := readAfterBoot("second boot of the same binary"); again != installed {
		t.Errorf("the second boot changed pg_textsearch extversion from %q to %q", installed, again)
	}
}

// Real boots retain Postgres's pg_textsearch refusal and name the server remedy.
// One database searches an extension directory without pg_textsearch. The other runs on
// the pinned Postgres with the extension files present but the library not preloaded.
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
	}{
		{
			name:     "extension files missing",
			database: func(t *testing.T) string {
				path := extensionsWithoutTextsearch(t, postgres)
				return testdb.DatabaseOn(t, serverURL, "template0", "dispatch_no_textsearch",
					"extension_control_path="+strings.ReplaceAll(url.QueryEscape(path), "+", "%20"))
			},
			sqlstate: "SQLSTATE " + pgerrcode.FeatureNotSupported,
			postgres: "is not available",
		},
		{
			name:     "library not preloaded",
			database: func(t *testing.T) string {
				return testdb.DatabaseOn(t, postgresWithoutPreload(t, postgres), "template0", "dispatch_no_preload")
			},
			sqlstate: "SQLSTATE " + pgerrcode.RaiseException,
			postgres: "pg_textsearch library not loaded",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			databaseURL := row.database(t)
			process := startDispatchProcessWith(t, databaseURL, dispatchOptions{})
			process.WaitExit(t, "its boot on a server that cannot load pg_textsearch")
			output := process.Output.String()
			if code := process.Cmd.ProcessState.ExitCode(); code != 1 {
				t.Errorf("the boot exited %d, want 1:\n%s", code, output)
			}
			for _, want := range [...]string{"dispatch: migrate database", "pg_textsearch", row.sqlstate, row.postgres,
				"shared_preload_libraries", "cloudsql.enable_pg_textsearch"} {
				if !strings.Contains(output, want) {
					t.Errorf("the boot's refusal did not name %q:\n%s", want, output)
				}
			}
			for _, line := range process.logLines("dispatch: migrate database") {
				t.Log(line)
			}
		})
	}
}

// Only this connection's extension search path changes. Runfiles and the service's
// default extension path are left intact, including for tests running on the service.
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
