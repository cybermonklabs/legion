package main

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/sqlstate"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

// A real boot creates pg_textsearch rather than inheriting it, and a second boot keeps it.
// DISPATCH_TEST_DATABASE_URL needs a PostgreSQL 18 superuser, pgvector and pg_textsearch preloaded.
func TestABootCreatesPgTextsearchInADatabaseMadeFromTemplate0(t *testing.T) {
	t.Parallel()
	serverURL := strings.TrimSpace(os.Getenv(storetest.DatabaseURLEnv))
	if serverURL == "" {
		t.Skip(storetest.DatabaseURLEnv + " is not set")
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

	options := dispatchOptions{Binary: cmdtest.Build(t, "envoy-dispatch")}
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
// DISPATCH_TEST_NO_TEXTSEARCH_DATABASE_URL needs PostgreSQL 18 without pg_textsearch files.
// DISPATCH_TEST_TEXTSEARCH_NOT_PRELOADED_DATABASE_URL needs its files without the preload.
// Both servers need pgvector and a superuser login.
func TestABootOnAServerThatCannotLoadPgTextsearchSaysWhatItNeeds(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		variable string
		sqlstate string
		postgres string
	}{
		{
			name:     "extension files missing",
			variable: "DISPATCH_TEST_NO_TEXTSEARCH_DATABASE_URL",
			sqlstate: pgerrcode.FeatureNotSupported,
			postgres: "is not available",
		},
		{
			name:     "library not preloaded",
			variable: "DISPATCH_TEST_TEXTSEARCH_NOT_PRELOADED_DATABASE_URL",
			sqlstate: pgerrcode.RaiseException,
			postgres: "pg_textsearch library not loaded",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			serverURL := strings.TrimSpace(os.Getenv(row.variable))
			if serverURL == "" {
				t.Skip(row.variable + " is not set")
			}
			databaseURL := testdb.DatabaseOn(t, serverURL, "template0", "dispatch_textsearch_refusal")
			process := startDispatchProcessWith(t, databaseURL, dispatchOptions{})
			process.WaitExit(t, "its boot on a server that cannot load pg_textsearch")
			output := process.Output.String()
			if code := process.Cmd.ProcessState.ExitCode(); code != 1 {
				t.Errorf("the boot exited %d, want 1:\n%s", code, output)
			}
			if !sqlstate.TextNamesSQLState(output, row.sqlstate) {
				t.Errorf("the boot's refusal did not name SQLSTATE %s:\n%s", row.sqlstate, output)
			}
			for _, want := range [...]string{"dispatch: migrate database", "pg_textsearch", row.postgres,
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
