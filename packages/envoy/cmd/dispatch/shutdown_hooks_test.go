//go:build testhooks

package main

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/upkeep"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The rows here tell a write's backend from another by the transaction name dispatchd-test gives
// it (docs.SettlementApplicationName, api.IssuePatchApplicationName), which only the testhooks
// build declares.

// inFlightSettleDelay is the settle delay (DISPATCH_TEST_SETTLE_DELAY) of the row below. It is
// longer than the row's steps from the edit to taking the issue's lock and seeing the title change
// queued behind it, so the edit's own timer fires behind that lock, and the row waits for the
// timer's settlement to queue there before it signals: Shutdown then finds that settlement in
// flight rather than an armed timer it can stop. A timer that fired before the row took the lock
// would settle the document before the signal, leaving nothing owed at shutdown, and the row fails
// at its wait for that settlement, at once, on the document owing none while the row holds the
// lock. The row waits the delay out before it signals, so the delay is as short as that rule lets
// it be: a build-cluster Job runs the row 20 times and reads, from the row's line "the title
// change queued behind the issue lock ... after the edit", the largest time from the edit to that
// point (read at testwait's pace, so up to 10 ms past it), and the delay is at least five times
// that largest value, 400 ms while it is at most 80 ms. Two Jobs of 20 runs on CI's runner size (4
// CPU) read at most 6.7 ms and 13.6 ms.
const inFlightSettleDelay = 400 * time.Millisecond

// A request in flight can hold the HTTP drain for its whole share of the budget, here a title change
// queued behind another writer's lock on the issue for the drain (quickHTTPDrain). The edit's
// own settlement timer fires inFlightSettleDelay after the edit, and its settlement waits behind
// the same lock before the signal. The document service starts once the drain's share ends and
// finds that timer already fired, so it has no timer to stop: it runs its own settlement of the
// document beside the timer's, joins the timer's, and reports the document settled. The lock is
// released once Shutdown's settlement is queued behind it too, so Shutdown has read the document
// owing its settlement before the timer's settlement can commit. Each of the row's waits goes
// through internal/testwait with no bound of its own: for the title change's backend behind the
// lock; for the timer's settlement beside it, which fails at once if that settlement committed
// before the row took the lock; and for Shutdown's, which fails at once if Shutdown's drain budget
// stopped it short of the lock. The row logs the time from the edit to the title change queued
// behind the lock, which sizes inFlightSettleDelay. Before the edit, the row waits for search
// upkeep to apply the marks the issue's create left (waitForSearchUpkeepToApplyTheIssue), so its
// worker has finished taking the issue's lock before the row starts its timed edit.
func TestSIGTERMWhileARequestHoldsHTTPShutdownStillSettlesTheOwedDocument(t *testing.T) {
	// Not parallel: the test must take the issue's lock before the edit's timer fires,
	// inFlightSettleDelay after the edit, and load could stretch the steps between past that.
	database := storetest.Open(t)
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{
		SettleDelay: inFlightSettleDelay,
		Env:         map[string]string{"DISPATCH_TEST_HTTP_DRAIN": quickHTTPDrain.String()},
	})
	process.waitHealthy(t)
	key, artifactID := process.createIssue(t)
	waitForSearchUpkeepToApplyTheIssue(t, database, key)
	process.editOwingSettlement(t, database, artifactID)
	edited := time.Now()

	holder := lockIssue(t, database, key)
	go func() {
		// Its answer is not this test's.
		_, _ = process.renameIssue(key, "Renamed")
	}()
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("Dispatch's output:\n%s", process.Output.String())
		}
	})
	// The edit's settlement queues behind the same lock inFlightSettleDelay after the edit, so a
	// count of waiters could pass with the title change still on its way: watch the title change's
	// own backend.
	titlePID := waitForRenameBehind(t, database, holder)
	t.Logf("the title change queued behind the issue lock %v after the edit", time.Since(edited))
	// The timer's settlement names its own transaction under the test hooks. No other owner-lock
	// waiter can stand in for it. The wait has no bound of its own. A settlement takes the issue's
	// lock before it commits, so none commits while the row holds that lock, and a document that
	// owes no settlement now was settled before the row took it: the edit's timer fired first, and
	// no timer settlement will queue. The row fails at once on that, naming it.
	timer := testwait.Until(t, "the edit's settlement timer to queue its named settlement behind the issue lock beside the title change (its backend PIDs)", func() ([]uint32, bool) {
		pids, err := storetest.SessionsBehind(context.Background(), database, holder, docs.SettlementApplicationName, store.OwnerLockStatement)
		if err != nil {
			t.Fatal(err)
		}
		if len(pids) == 0 && !settlementOwed(t, database, artifactID) {
			number, _, _ := latestVersion(t, database, artifactID)
			t.Fatalf("the edit's settlement timer fired and its settlement committed before the row took the issue's lock: "+
				"the document owes no settlement %v after the edit, its latest version is %d, and no settlement waits on the lock, "+
				"so the signal would find nothing owed (inFlightSettleDelay %v is shorter than the row's steps from the edit to the lock)",
				time.Since(edited), number, inFlightSettleDelay)
		}
		if len(pids) > 1 {
			t.Fatalf("before SIGTERM, settlement backends %v queue behind the issue lock, want exactly the timer's one settlement", pids)
		}
		return pids, len(pids) == 1
	})
	timerPID := timer[0]
	t.Logf("the edit's settlement queued behind the issue lock %v after the edit", time.Since(edited))

	signalled := process.Terminate(t)
	process.WaitForOutput(t, `msg="dispatch: settle documents with requests still in flight"`)
	t.Logf("the document service started with the request in flight %v after SIGTERM", time.Since(signalled))
	// Shutdown's worker for the document reads that it owes a settlement and runs its own, which
	// queues behind the issue's lock on a backend distinct from the timer's: the timer that fired
	// stays registered while its settlement waits there, so Shutdown settles the document as one
	// whose timer was armed, loading its room if need be (settleRoomWithin's mayLoad), and no check
	// between its read and the issue's lock ends that settlement here. Only then is the lock
	// released, so Shutdown has read the document owing its settlement before the timer's can
	// commit. The wait has no bound of its own. Shutdown's drain budget ending before its
	// settlement reaches the lock makes that second settlement impossible, and the process logs
	// it: the row fails at once on that line.
	notTimer := func(pid uint32) bool { return pid != timerPID }
	waiting := testwait.Until(t, "Shutdown's named settlement to queue behind the issue lock on a backend other than the timer's (the settlement backend PIDs)", func() ([]uint32, bool) {
		pids, err := storetest.SessionsBehind(context.Background(), database, holder, docs.SettlementApplicationName, store.OwnerLockStatement)
		if err != nil {
			t.Fatal(err)
		}
		queued := slices.ContainsFunc(pids, notTimer)
		if !queued {
			output := process.Output.String()
			for _, stopped := range []string{"stop document settlement before durable append drain", "document settlement stopped at the shutdown budget"} {
				if strings.Contains(output, stopped) {
					t.Fatalf("Shutdown's drain budget stopped its settlement before it queued behind the issue lock (%q, with settlement backends %v behind the lock)", stopped, pids)
				}
			}
		}
		return pids, queued
	})
	shutdownPID := waiting[slices.IndexFunc(waiting, notTimer)]
	if titlePID == timerPID || titlePID == shutdownPID || timerPID == shutdownPID {
		t.Fatalf("the title change, timer's settlement and Shutdown's settlement must use different backends, got %d, %d and %d", titlePID, timerPID, shutdownPID)
	}
	t.Logf("the title change pid %d", titlePID)
	t.Logf("the timer's settlement pid %d", timerPID)
	t.Logf("Shutdown's settlement pid %d", shutdownPID)
	if err := holder.Rollback(context.Background()); err != nil {
		t.Fatalf("release the issue lock: %v", err)
	}
	process.WaitExit(t, "SIGTERM")
	t.Logf("released the issue lock with settlement backends %v waiting; exited %v after SIGTERM", waiting, time.Since(signalled))
	process.checkSettledAtShutdown(t, database, artifactID)
}

// waitForSearchUpkeepToApplyTheIssue waits, through internal/testwait with no bound of its own,
// for search upkeep to have activated and applied every mark of the issue key (upkeep.OwnSources).
// Until then its worker takes the issue's owner lock - the activation's reconciliation of the
// issue's pending text, or the batch that applies its marks (store.LockOwners) - so the row waits
// until the worker has finished taking that lock before it starts its timed edit.
func waitForSearchUpkeepToApplyTheIssue(t *testing.T, database *store.Store, key string) {
	t.Helper()
	testwait.Until(t, "search upkeep to activate and apply every mark of "+key, func() (bool, bool) {
		var applied bool
		if err := database.Pool.QueryRow(context.Background(), `select
			coalesce((select activated_at is not null and marking from search_upkeep_state), false)
			and not exists (select from search_upkeep_marks where source = any($1) and key = $2)`,
			upkeep.OwnSources, key).Scan(&applied); err != nil {
			t.Fatalf("read search upkeep's state and the marks of %s: %v", key, err)
		}
		return applied, applied
	})
}

// waitForRenameBehind returns the title change's backend PID once it queues behind holder's
// issue lock. dispatchd-test's PATCH names its transaction (api.IssuePatchApplicationName), so
// another writer running the same owner-lock statement cannot satisfy this wait. The shared wait
// sets no bound of its own.
func waitForRenameBehind(t *testing.T, database *store.Store, holder pgx.Tx) uint32 {
	t.Helper()
	return storetest.WaitForSessionBehind(t, database, holder, api.IssuePatchApplicationName, store.OwnerLockStatement)
}
