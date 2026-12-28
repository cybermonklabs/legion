package main

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

func TestDispatchBootMovesTheChangesACrashLeftPendingBeforeItServes(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"off", "on"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			checkChangeOutboxBootDrain(t, mode)
		})
	}
}

func checkChangeOutboxBootDrain(t *testing.T, mode string) {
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
		t.Fatalf("leave two pending changes as a crash between commit and drain leaves them: %v", err)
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
	process := stepProcess(t, database, env)
	storetest.WaitForLockWaiters(t, lock, 1)
	const applicationPath = "/api/v1/projects"
	if mode == "on" {
		answer := process.send(t, http.MethodGet, applicationPath, "", asUser(dispatchTestLogin))
		if answer.status != http.StatusServiceUnavailable || answer.code() != "NOT_READY" {
			t.Fatalf("application response while the drain is held = %s, want NOT_READY", answer)
		}
	} else {
		probe, cancel := context.WithTimeout(ctx, time.Second)
		defer cancel()
		req, err := http.NewRequestWithContext(probe, http.MethodGet, process.url(applicationPath), nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header = asUser(dispatchTestLogin)
		response, err := dispatchTestClient.Do(req)
		if err == nil {
			response.Body.Close()
			t.Fatalf("application replied %s while the drain is held; want no HTTP response", response.Status)
		}
		if !errors.Is(err, context.DeadlineExceeded) || probe.Err() != context.DeadlineExceeded {
			t.Fatalf("request while the drain is held: %v; want it to wait on the inherited socket until the probe ends", err)
		}
	}
	if err := lock.Commit(ctx); err != nil {
		t.Fatalf("release the change-log lock: %v", err)
	}
	waitReadyz(t, process)
	process.call(t, http.MethodGet, applicationPath, "", http.StatusOK)
	var moved int
	if err := database.Pool.QueryRow(ctx, `
		select count(*) from delivery_changes
		where repo = 'CRASH' and ref in ('CRASH-2', 'CRASH-1') and at >= $1
	`, beforeBoot).Scan(&moved); err != nil {
		t.Fatal(err)
	}
	if moved != 2 {
		t.Errorf("the change log holds %d of the two moved changes stamped at or after boot (%s), want both", moved, beforeBoot)
	}
	var left int
	if err := database.Pool.QueryRow(ctx, `select count(*) from delivery_changes_pending where repo = 'CRASH'`).Scan(&left); err != nil {
		t.Fatal(err)
	}
	if left != 0 {
		t.Errorf("%d of the crash's changes are still pending after the boot", left)
	}
}
