package embedqueue

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/store/kepttriggers"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
	"github.com/cybermonklabs/legion/internal/testkit/logtest"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
)

// A process recounts search upkeep only after the part of a day that it drew, then once a day. A
// recount that fails runs again after an hour, and one that finds the gate off looks again after a
// second.
func TestAProcessRecountsSearchUpkeepAfterItsDrawnTimeThenDaily(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	mustExec(t, db.Pool, kepttriggers.DropSQL)
	seedIssue(t, db, "DAILY", "DAILY-1", "A current issue")
	withCoverageWrite(t, db, func(tx pgx.Tx) { saveHeadIssueVector(t, tx, "DAILY-1", configuredIdentity) })
	stop := headCoverageWorker(t, db, nil)()
	waitForHeadCoverage(t, db)
	stop()

	start := time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC)
	fake := clocktest.New(start)
	waits, recounts := make(chan time.Time, 1), 0
	serving := make(chan struct{})
	close(serving)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	deps := withAfterRecountInputsLocked(t, CountsDeps{
		Store: db, Serving: serving, recountRandom: func() float64 { return 0.25 },
		Clock: waitClock{fake, func(until time.Time) { waits <- until }},
	}, func() { recounts++ })
	go func() {
		defer close(done)
		RunUpkeepRecount(ctx, deps)
	}()
	defer func() { cancel(); testwait.Receive(t, "the recount loop to stop", done) }()
	expect := func(what string, until time.Time, after int) {
		t.Helper()
		if got := testwait.Receive(t, what, waits); !got.Equal(until) || recounts != after {
			t.Fatalf("%s: the loop waits until %v after %d recounts, want %v after %d", what, got, recounts, until, after)
		}
		fake.AwaitArmedAt(t, what, until)
	}

	first := start.Add(6 * time.Hour)
	expect("the wait before the first recount", first, 0)
	fake.Set(first)
	second := first.Add(24 * time.Hour)
	expect("the wait after the first recount", second, 1)

	hold, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = hold.Rollback(context.Background()) }()
	mustExec(t, hold, `lock table handoffs in access exclusive mode`)
	fake.Set(second)
	storetest.WaitForLockWaiters(t, hold, 1)
	bound := second.Add(30 * time.Minute)
	fake.AwaitArmedAt(t, "the recount's bound", bound)
	fake.Set(bound)
	retried := bound.Add(time.Hour)
	expect("the wait after a recount that its bound ended", retried, 1)
	if err := hold.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the server to end the recount that its bound cut", func() bool {
		var free bool
		if err := db.Pool.QueryRow(ctx, upkeepRecountLock).Scan(&free); err != nil {
			t.Fatal(err)
		}
		return free
	})
	fake.Set(retried)
	third := retried.Add(24 * time.Hour)
	expect("the wait after the recount that ran again", third, 2)

	mustExec(t, db.Pool, `update search_upkeep_state set marking = false, activated_at = null where id`)
	fake.Set(third)
	expect("the wait with the gate off", third.Add(time.Second), 2)
}

func TestTheUpkeepWorkerFoldsKeptCountsOnlyUntilTheSwitch(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	seedIssue(t, db, "SCHED", "SCHED-1", "A write waiting for a pre-switch fold")
	enqueueWindow(t, db.Pool, "document_block", "legacy-only", "b1", "An old window that prevents activation", "b1")
	start := time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC)
	fake := clocktest.New(start)
	waits := make(chan time.Time, 1)
	serving := make(chan struct{})
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		RunUpkeepRecount(ctx, CountsDeps{
			Store: db, Serving: serving, foldRandom: func() float64 { return 0.25 }, recountRandom: func() float64 { return 0.5 },
			Clock: waitClock{fake, func(until time.Time) {
				select {
				case waits <- until:
				case <-ctx.Done():
				}
			}},
		})
	}()
	defer func() { cancel(); testwait.Receive(t, "the kept-fold worker to stop", done) }()
	checkDeltas := func(wantEmpty bool) {
		t.Helper()
		var empty bool
		if err := db.Pool.QueryRow(t.Context(), `select not exists (select from search_coverage_deltas)`).Scan(&empty); err != nil || empty != wantEmpty {
			t.Fatalf("the delta table is empty=%t, %v, want %t", empty, err, wantEmpty)
		}
	}
	checkDeltas(false)
	fake.Advance(time.Hour)
	checkDeltas(false)
	close(serving)
	expect := func(until time.Time) {
		t.Helper()
		if got := testwait.Receive(t, "the worker's next scheduled pass", waits); !got.Equal(until) {
			t.Fatalf("next pass at %v, want %v", got, until)
		}
		fake.AwaitArmedAt(t, "the worker's next scheduled pass", until)
	}
	first := fake.Now().Add(10*time.Second + 250*time.Millisecond)
	expect(first)
	fake.Set(first)
	second := first.Add(10*time.Second + 250*time.Millisecond)
	expect(second)
	checkDeltas(true)
	requireKeptItems(t, db, 2, 0)
	seedIssue(t, db, "SCHED", "SCHED-2", "Another committed write between folds")
	checkDeltas(false)
	fake.Set(second)
	third := second.Add(10*time.Second + 250*time.Millisecond)
	expect(third)
	checkDeltas(true)
	requireKeptItems(t, db, 3, 0)
	mustExec(t, db.Pool, `insert into search_upkeep_switched (id) values (true)`)
	mustExec(t, db.Pool, `drop table search_coverage_counts, search_coverage_deltas`)
	fake.Set(third)
	daily := start.Add(13 * time.Hour)
	expect(daily)
	fake.Set(daily)
	expect(daily.Add(time.Second))
}

func TestAFailedKeptFoldRetriesWithoutMovingOrLosingItsDeltas(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	seedIssue(t, db, "RETRY", "RETRY-1", "A write the first fold must keep")
	mustExec(t, db.Pool, `alter table search_coverage_counts add constraint test_refuse_fold check (kind <> 'issue') not valid`)
	fake := clocktest.New(time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC))
	waits := make(chan time.Time, 1)
	records := new(logtest.Recorder)
	serving := make(chan struct{})
	close(serving)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		RunUpkeepRecount(ctx, CountsDeps{
			Store: db, Serving: serving, Logger: slog.New(records),
			foldRandom: func() float64 { return 0 }, recountRandom: func() float64 { return 0.5 },
			Clock: waitClock{fake, func(until time.Time) {
				select {
				case waits <- until:
				case <-ctx.Done():
				}
			}},
		})
	}()
	defer func() { cancel(); testwait.Receive(t, "the failed-fold worker to stop", done) }()
	expect := func() time.Time {
		t.Helper()
		until := testwait.Receive(t, "the next fold", waits)
		fake.AwaitArmedAt(t, "the next fold", until)
		return until
	}
	first := expect()
	fake.Set(first)
	second := expect()
	if !second.Equal(first.Add(10 * time.Second)) {
		t.Fatalf("failed fold retries at %v, want %v", second, first.Add(10*time.Second))
	}
	requireKeptItems(t, db, 1, 0)
	var owed bool
	if err := db.Pool.QueryRow(t.Context(), `select exists (select from search_coverage_deltas)
		and not exists (select from search_coverage_counts where kind = 'issue')`).Scan(&owed); err != nil || !owed {
		t.Fatalf("failed fold preserved its deltas without a base write=%t, %v", owed, err)
	}
	failures := 0
	for _, record := range records.Records() {
		if record.Level == slog.LevelError && record.Message == "dispatch embedqueue: coverage counts fold failed; it runs again at the next period" {
			failures++
		}
	}
	if failures != 1 {
		t.Fatalf("the first failed fold logged %d errors, want 1", failures)
	}
	mustExec(t, db.Pool, `alter table search_coverage_counts drop constraint test_refuse_fold`)
	fake.Set(second)
	expect()
	requireKeptItems(t, db, 1, 0)
	var empty bool
	if err := db.Pool.QueryRow(t.Context(), `select not exists (select from search_coverage_deltas)`).Scan(&empty); err != nil || !empty {
		t.Fatalf("the next fold drained its deltas=%t, %v", empty, err)
	}
}
