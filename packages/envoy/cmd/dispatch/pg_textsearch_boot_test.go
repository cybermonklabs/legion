package main

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

// If this test fails because it is brittle, delete it.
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

func TestABootOnAServerThatCannotLoadPgTextsearchSaysWhatItNeeds(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, dsnSetting, sqlstate string
		offered                    bool
	}{
		{"extension not offered", "DISPATCH_TEST_NO_TEXTSEARCH_DATABASE_URL", pgerrcode.FeatureNotSupported, false},
		{"extension not preloaded", "DISPATCH_TEST_TEXTSEARCH_NOT_PRELOADED_DATABASE_URL", pgerrcode.RaiseException, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			serverURL := os.Getenv(row.dsnSetting)
			if serverURL == "" {
				t.Fatalf("the refusal test needs its declared PostgreSQL service: %s", row.dsnSetting)
			}
			dsn := testdb.DatabaseOn(t, serverURL, "template0", "dispatch_textsearch_refusal")
			db, err := pgx.Connect(ctx, dsn)
			if err != nil {
				t.Fatalf("connect to the declared variant: %v", err)
			}
			t.Cleanup(func() { db.Close(context.Background()) })
			var offered bool
			if err := db.QueryRow(ctx, `select exists (select from pg_available_extensions where name = 'pg_textsearch')`).Scan(&offered); err != nil || offered != row.offered {
				t.Fatalf("pg_textsearch offered = %t, %v; want %t", offered, err, row.offered)
			}
			_, err = db.Exec(ctx, `create extension pg_textsearch`)
			var pgErr *pgconn.PgError
			if !errors.As(err, &pgErr) || pgErr.Code != row.sqlstate {
				t.Fatalf("the fixture's CREATE EXTENSION returned %v, want SQLSTATE %s", err, row.sqlstate)
			}

			process := startDispatchProcessWith(t, dsn, dispatchOptions{})
			process.WaitExit(t, "refusal of a server without usable pg_textsearch")
			output := process.Output.String()
			if code := process.Cmd.ProcessState.ExitCode(); code != 1 {
				t.Fatalf("Dispatch exit = %d, want 1:\n%s", code, output)
			}
			for _, diagnostic := range []string{"pg_textsearch", row.sqlstate, "shared_preload_libraries", "cloudsql.enable_pg_textsearch"} {
				if !strings.Contains(output, diagnostic) {
					t.Errorf("boot refusal did not identify %s:\n%s", diagnostic, output)
				}
			}
			var installed bool
			if err := db.QueryRow(ctx, `select exists (select from pg_extension where extname = 'pg_textsearch')`).Scan(&installed); err != nil || installed {
				t.Fatalf("pg_textsearch installed after refusing = %t, %v; want false", installed, err)
			}
		})
	}
}
