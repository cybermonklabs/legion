package main

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverytest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestDispatchStartsAndStopsWhileAWriteHoldsTheChangeLog: two changes that a crash left waiting
// cannot reach the change log while another transaction holds its lock. A server that starts then
// serves all the same. One that stops ends its wait for the lock and leaves the changes to the next
// server, which moves both once the lock is free.
func TestDispatchStartsAndStopsWhileAWriteHoldsTheChangeLog(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"off", "on"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			checkStartsAndStopsWhileTheChangeLogIsHeld(t, mode)
		})
	}
}

func checkStartsAndStopsWhileTheChangeLogIsHeld(t *testing.T, mode string) {
	t.Helper()
	database := storetest.Open(t)
	env := stepEnvironment(t, database)
	env["DISPATCH_MIGRATE_STEP"] = mode
	if mode == "on" {
		releaseResult(t, env, 0, "", "migrate")
	}
	ctx := t.Context()
	recorded := time.Now().Add(-time.Hour).UTC().Truncate(time.Microsecond)
	if _, err := database.Pool.Exec(ctx, `
		insert into delivery_changes_pending (at, kind, repo, ref)
		values ($1, 'issue_filings', 'CRASH', 'CRASH-2'), ($1, 'issue_facts', 'CRASH', 'CRASH-1')
	`, recorded); err != nil {
		t.Fatalf("leave two pending changes as a crash between commit and move leaves them: %v", err)
	}
	var beforeBoot time.Time
	if err := database.Pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&beforeBoot); err != nil {
		t.Fatal(err)
	}
	lock, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lock.Rollback(context.Background()) }()
	if _, err := lock.Exec(ctx, `select pg_advisory_xact_lock(6900, 0)`); err != nil {
		t.Fatalf("hold the delivery change log: %v", err)
	}
	serve := func() *dispatchProcess {
		t.Helper()
		process := stepProcess(t, database, env)
		waitReadyz(t, process)
		process.call(t, http.MethodGet, "/api/v1/projects", "", http.StatusOK)
		deliverytest.AwaitChangeLogTurn(t, database)
		return process
	}
	count := func(statement string, args ...any) (n int) {
		t.Helper()
		if err := database.Pool.QueryRow(testwait.Context(t), statement, args...).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	first := serve()
	first.Terminate(t)
	first.WaitExit(t, "SIGTERM while its move waits for the change log's lock")
	if turns := deliverytest.ChangeLogTurns(t, database); len(turns) != 0 {
		t.Errorf("sessions still wait for the change log's lock after the server stopped: %+v", turns)
	}
	if left := count(`select count(*) from delivery_changes_pending where repo = 'CRASH'`); left != 2 {
		t.Errorf("%d changes wait after the server stopped, want the two the crash left", left)
	}

	serve()
	if err := lock.Commit(ctx); err != nil {
		t.Fatalf("release the change-log lock: %v", err)
	}
	deliverytest.AwaitNoWaitingChange(t, database)
	if moved := count(`select count(*) from delivery_changes where repo = 'CRASH' and ref in ('CRASH-2', 'CRASH-1') and at >= $1`, beforeBoot); moved != 2 {
		t.Errorf("the change log holds %d of the two moved changes stamped at or after boot (%s), want both", moved, beforeBoot)
	}
}
