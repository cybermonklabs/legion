//go:build testhooks

package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestMigrateEndsTheEndlessReadOfAListedLoginAlone(t *testing.T) {
	t.Parallel()
	const version = 29991231000001
	ctx := testwait.Context(t)
	database := storetest.Open(t)
	tableWithRows(t, database, "end_t")
	env := migrateEnv(t, databaseURLOf(t, database))
	env["DISPATCH_TEST_MIGRATIONS"] = extraMigrations(t, map[string]string{
		fmt.Sprintf("%d_end_t.up.sql", version): "set local lock_timeout = '500ms';\nlock table public.end_t in access exclusive mode nowait;\nalter table public.end_t add column v integer;\n",
	})
	applied := func() bool {
		return migrateRead[bool](t, database, "select exists (select 1 from schema_migrations where version = $1)", int64(version))
	}

	config := database.Pool.Config().ConnConfig
	env[store.EndLoginsSetting] = config.User
	refusal := releaseResult(t, env, 1, store.EndLoginsSetting+": it lists "+config.User, "migrate")
	t.Logf("SHOWN own login listed, exit 1:\n%s", refusal)
	if !strings.Contains(refusal, "the run's own login") || applied() {
		t.Errorf("migrate with its own login listed applied the migration: %t; its output:\n%s", applied(), refusal)
	}

	reader := testdb.OtherLogin(t, config)
	login, pid := reader.Config().User, reader.PgConn().PID()
	migrateSQL(t, database, "grant select on end_t to "+login)
	if _, err := reader.Exec(ctx, "set statement_timeout = 0"); err != nil {
		t.Fatal(err)
	}
	ended := make(chan error, 1)
	go func() {
		_, err := reader.Exec(context.WithoutCancel(ctx), "select k, pg_sleep(600) from end_t")
		ended <- err
	}()
	t.Cleanup(func() {
		_, _ = database.Pool.Exec(context.Background(), "select pg_terminate_backend($1)", pid)
	})
	testwait.Eventually(t, "the endless read to hold end_t", func() bool {
		return migrateRead[bool](t, database, "select exists (select 1 from pg_locks where pid = $1 and granted and relation = 'end_t'::regclass)", pid)
	})

	delete(env, store.EndLoginsSetting)
	env[migrateTestRetryBudgetSetting] = "2s"
	t.Logf("SHOWN empty list, exit 1:\n%s", releaseResult(t, env, 1, "could not obtain lock on relation", "migrate"))
	select {
	case err := <-ended:
		t.Fatalf("the endless read returned (%v) under an empty list, want it still running", err)
	default:
	}

	env[store.EndLoginsSetting] = login
	delete(env, migrateTestRetryBudgetSetting)
	output := releaseResult(t, env, 0, "migrate: completed release build", "migrate")
	t.Logf("SHOWN reader's login listed, exit 0:\n%s", output)
	err := testwait.Receive(t, "the endless read to end", ended)
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); !ok || pgErr.Code != pgerrcode.AdminShutdown {
		t.Errorf("the endless read returned %v, want SQLSTATE %s", err, pgerrcode.AdminShutdown)
	}
	if !applied() {
		t.Error("migrate exited 0 without the migration's version")
	}
	var lines []string
	for line := range strings.Lines(output) {
		if strings.Contains(line, "pgmigrate: ended the session of a listed login") {
			lines = append(lines, line)
		}
	}
	if len(lines) != 1 || !strings.Contains(lines[0], login) || !strings.Contains(lines[0], fmt.Sprint(pid)) || !strings.Contains(lines[0], "end_t") {
		t.Errorf("migrate logged the ended sessions as %q, want one line with %s, %d and end_t", lines, login, pid)
	}
}
