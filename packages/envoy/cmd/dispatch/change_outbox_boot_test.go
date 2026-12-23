package main

import (
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestDispatchBootMovesTheChangesACrashLeftPendingBeforeItServes: two change rows a Legion facts
// write and a Legion filings write recorded in the change log's outbox, their process killed
// between its commit and its drain while no other process was alive, are moved into
// delivery_changes by the next server's boot before it serves an application request. The
// log holds each change stamped at the drain's own time (migration 20261127133240), with
// nothing left pending. The drain's notification wakes every hub
// (TestAChangeACrashLeftPendingWakesASubscribedViewOnceTheBootDrains holds a hub to the wake).
func TestDispatchBootMovesTheChangesACrashLeftPendingBeforeItServes(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"off", "on"} {
		t.Run(mode, func(t *testing.T) {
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
	started := time.Now()
	process := stepProcess(t, database, env)
	waitReadyz(t, process)
	const applicationPath = "/api/v1/projects"
	process.call(t, http.MethodGet, applicationPath, "", http.StatusOK)
	served := time.Since(started)
	drained := logLine("dispatch: moved the delivery changes left pending into the change log", "moved", "2")
	request := logLine(accesslog.Message, "path", applicationPath)
	testwait.Until(t, "the first application request to appear after the boot drain in the log", func() (*cmdtest.LockedBuffer, bool) {
		at := process.logIndex(request)
		if at < 0 {
			return process.Output, false
		}
		if drainedAt := process.logIndex(drained); drainedAt < 0 || drainedAt >= at {
			t.Fatalf("the first application response was logged as line %d, before the boot drain (line %d):\n%s", at, drainedAt, process.Output.String())
		}
		return nil, true
	})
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
	t.Logf("the boot moved both pending changes before it served; it served %s after it started", served.Round(time.Millisecond))
}
