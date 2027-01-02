package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"

	"github.com/cybermonklabs/legion/dispatch/internal/duty"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
)

func TestEndSearchIndexStepEndsTheRunningStep(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := storetest.Open(t)
	env := envGetter(map[string]string{"DATABASE_URL": database.Pool.Config().ConnString()})
	run := func(what string, exit int, says string, args ...string) {
		t.Helper()
		var stdout, stderr bytes.Buffer
		if code := runSubcommand(ctx, append([]string{"end-search-index-step"}, args...), env, &stdout, &stderr); code != exit || !strings.Contains(stdout.String()+stderr.String(), says) {
			t.Errorf("%s: exit %d, %q, want %d and %q", what, code, stdout.String()+stderr.String(), exit, says)
		}
	}
	run("with an argument", 2, "envoy-dispatch end-search-index-step", "search_items_bm25")
	run("with no step running", 1, "there is no step to end: none runs, or a short one, which ends by itself within 5 seconds, or one that is older than 16 minutes")

	conn, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `set local application_name = '`+store.SearchIndexStepApplicationName+`'`); err != nil {
		t.Fatal(err)
	}
	if held, err := duty.TryTransactionLease(ctx, tx, "search-index-compaction"); err != nil || !held {
		t.Fatalf("the step's lease: %v, %v, want it", held, err)
	}
	pid := int64(tx.Conn().PgConn().PID())
	ended := make(chan error, 1)
	go func() {
		_, err := tx.Exec(ctx, `select pg_sleep(600) /* bm25_compact_step */`)
		_ = tx.Rollback(ctx)
		ended <- err
	}()
	testwait.Eventually(t, "the step to work", func() bool {
		var works bool
		if err := database.Pool.QueryRow(ctx, `select coalesce(bool_or(wait_event = 'PgSleep'), false) from pg_stat_activity where pid = $1`, pid).Scan(&works); err != nil {
			t.Fatal(err)
		}
		return works
	})
	run("with a step running", 0, "the step has ended")
	if err := testwait.Receive(t, "the step to end", ended); !store.ReadSQLState(err).Is(pgerrcode.QueryCanceled) {
		t.Errorf("the step ended with %v, want a cancel", err)
	}
}
