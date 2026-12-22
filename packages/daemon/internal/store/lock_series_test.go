package store

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/metrics/metricstest"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

const lockSeriesDelay = 300 * time.Millisecond

var errLockSeriesRollback = errors.New("roll back the lock series transaction")

func openObservedStore(t *testing.T, dsn string, observer pg.LockObserver) *Store {
	t.Helper()
	st, err := OpenGated(context.Background(), dsn, pg.Gate{}, nil, pg.WithLockObserver(observer))
	if err != nil {
		t.Fatalf("open the lock test database: %v", err)
	}
	st.Pool().UseProject(testProject)
	t.Cleanup(st.Close)
	return st
}

type lockEvent struct {
	label    string
	duration time.Duration
	took     bool
}

type lockRecorder struct {
	mu           sync.Mutex
	waits, holds []lockEvent
}

var _ pg.LockObserver = (*lockRecorder)(nil)

func (r *lockRecorder) LockWaited(label string, d time.Duration, took bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.waits = append(r.waits, lockEvent{label: label, duration: d, took: took})
}

func (r *lockRecorder) LockHeld(label string, d time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.holds = append(r.holds, lockEvent{label: label, duration: d})
}

func (r *lockRecorder) events(label string) (waits, holds []lockEvent) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, event := range r.waits {
		if event.label == label {
			waits = append(waits, event)
		}
	}
	for _, event := range r.holds {
		if event.label == label {
			holds = append(holds, event)
		}
	}
	return waits, holds
}

func requireLockCounts(t *testing.T, obs *lockRecorder, label string, wantWaits, wantHolds int) {
	t.Helper()
	waits, holds := obs.events(label)
	if len(waits) != wantWaits || len(holds) != wantHolds {
		t.Fatalf("%s: waits=%+v holds=%+v, want %d waits and %d holds", label, waits, holds, wantWaits, wantHolds)
	}
}

func TestPauseLockUsesPostgresPairAndDistinguishesLockSpaces(t *testing.T) {
	ctx := context.Background()
	obs := &lockRecorder{}
	st := openObservedStore(t, emptyDatabase(t), obs)
	const label = "pause_issue"
	if pg.KeyPauseIssue.Label() != label {
		t.Fatalf("pause label = %q, want %q", pg.KeyPauseIssue.Label(), label)
	}
	// Take a bigint whose bit pattern is exactly the two int32 halves. A repeat
	// of the registry take still counts once, and PostgreSQL holds both spaces.
	if err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock(
			(hashtext('legion.pause.issue')::bigint << 32) | (hashtext('LEGION-1')::bigint & 4294967295))`); err != nil {
			return err
		}
		for range 2 {
			if err := LockIssueForPause(ctx, tx, "LEGION-1"); err != nil {
				return err
			}
		}
		var spaces []int32
		if err := tx.QueryRow(ctx, `select array_agg(objsubid order by objsubid) from pg_locks
			where pid = pg_backend_pid() and locktype = 'advisory' and granted
			and classid::bigint = (hashtext('legion.pause.issue')::bigint & 4294967295)
			and objid::bigint = (hashtext('LEGION-1')::bigint & 4294967295)`).Scan(&spaces); err != nil {
			return err
		}
		if len(spaces) != 2 || spaces[0] != 1 || spaces[1] != 2 {
			return fmt.Errorf("PostgreSQL lock spaces = %v, want bigint (1) and int32 pair (2)", spaces)
		}
		requireLockCounts(t, obs, label, 1, 0)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	requireLockCounts(t, obs, label, 1, 1)
}

func TestTryLockCountsARefusal(t *testing.T) {
	t.Run("merge_read", testMergeReadLockCountsARefusal)
	t.Run("project", testProjectLockCountsARefusal)
	t.Run("claim_index_build", testClaimIndexBuildCountsARefusal)
}

func requireBigintLock(t *testing.T, ctx context.Context, p *Pool, pid int32, key int64) {
	t.Helper()
	var held bool
	if err := p.QueryRow(ctx, `select exists(select 1 from pg_locks
		where pid = $1 and locktype = 'advisory' and granted and objsubid = 1
		and (classid::bigint << 32 | objid::bigint) = $2::bigint)`, pid, key).Scan(&held); err != nil {
		t.Fatal(err)
	}
	if !held {
		t.Fatalf("PostgreSQL backend %d did not hold bigint key %d", pid, key)
	}
}

func requireTryEvents(t *testing.T, obs *lockRecorder, label string, wantHolds int, took ...bool) {
	t.Helper()
	waits, holds := obs.events(label)
	if len(waits) != len(took) || len(holds) != wantHolds {
		t.Fatalf("%s: waits=%+v holds=%+v, want immediate outcomes %v and %d holds", label, waits, holds, took, wantHolds)
	}
	for i, want := range took {
		if waits[i].took != want || waits[i].duration != 0 {
			t.Fatalf("%s: try %d = %+v, want took=%t and zero wait", label, i, waits[i], want)
		}
	}
}

func testMergeReadLockCountsARefusal(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	obs := &lockRecorder{}
	st := openObservedStore(t, emptyDatabase(t), obs)
	var key int64
	if err := st.Pool().QueryRow(ctx, "select hashtext('legion.merge_read')::bigint").Scan(&key); err != nil {
		t.Fatal(err)
	}
	first, ok, err := st.Pool().TakeMergeReadSlot(ctx)
	if err != nil || !ok {
		t.Fatalf("first take: %v, %v", ok, err)
	}
	defer first.Release(ctx)
	var pid int32
	if err := first.Transact(ctx, func(_ context.Context, tx pgx.Tx) error {
		pid = backendPID(tx)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	requireBigintLock(t, ctx, st.Pool(), pid, key)
	second, ok, err := st.Pool().TakeMergeReadSlot(ctx)
	if ok {
		defer second.Release(ctx)
	}
	if err != nil || ok {
		t.Fatalf("second take while first session holds the key: %v, %v", ok, err)
	}
	requireTryEvents(t, obs, "merge_read", 0, true, false)
	first.Release(ctx)
	first.Release(ctx)
	requireTryEvents(t, obs, "merge_read", 1, true, false)
	third, ok, err := st.Pool().TakeMergeReadSlot(ctx)
	if err != nil || !ok {
		t.Fatalf("take after release: %v, %v", ok, err)
	}
	third.Release(ctx)
	requireTryEvents(t, obs, "merge_read", 2, true, false, true)
}

func testProjectLockCountsARefusal(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	obs := &lockRecorder{}
	st := openObservedStore(t, emptyDatabase(t), obs)
	var key int64
	if err := st.Pool().QueryRow(ctx, "select hashtextextended('legion.daemon:LEGION', 0)").Scan(&key); err != nil {
		t.Fatal(err)
	}
	options := ProjectLockOptions{IdleBound: time.Minute}
	first, err := st.TakeProject(ctx, "LEGION", options)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = first.Release(ctx) }()
	requireBigintLock(t, ctx, st.Pool(), first.ServerPID(), key)
	second, err := st.TakeProject(ctx, "LEGION", options)
	if second != nil {
		defer func() { _ = second.Release(ctx) }()
	}
	if !errors.Is(err, ErrProjectHeld) {
		t.Fatalf("second take while first session holds the key: %v", err)
	}
	requireTryEvents(t, obs, "project", 0, true, false)
	for range 2 {
		if err := first.Release(ctx); err != nil {
			t.Fatal(err)
		}
	}
	requireTryEvents(t, obs, "project", 1, true, false)
	third, err := st.TakeProject(ctx, "LEGION", options)
	if err != nil {
		t.Fatalf("take after release: %v", err)
	}
	if err := third.Release(ctx); err != nil {
		t.Fatal(err)
	}
	requireTryEvents(t, obs, "project", 2, true, false, true)
}

func testClaimIndexBuildCountsARefusal(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	obs := &lockRecorder{}
	st := openObservedStore(t, migratedStoreTemplate.Clone(t, "legion_lock_series"), obs)
	if _, err := st.Pool().Exec(ctx, "drop index claims_architect"); err != nil {
		t.Fatal(err)
	}
	holder, err := st.Pool().BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if _, err := holder.Exec(ctx, "select pg_advisory_xact_lock(4849322681856246872)"); err != nil {
		t.Fatal(err)
	}
	if err := st.BuildClaimIndexes(ctx); !errors.Is(err, ErrClaimIndexBuildHeld) {
		t.Fatalf("build with a conflicting session: %v, want ErrClaimIndexBuildHeld", err)
	}
	requireTryEvents(t, obs, "claim_index_build", 0, false)
	var present bool
	if err := st.Pool().QueryRow(ctx, "select to_regclass('claims_architect') is not null").Scan(&present); err != nil {
		t.Fatal(err)
	}
	if present {
		t.Fatal("the refused build created claims_architect")
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := st.BuildClaimIndexes(ctx); err != nil {
		t.Fatalf("build after release: %v", err)
	}
	requireTryEvents(t, obs, "claim_index_build", 1, false, true)
	var valid bool
	if err := st.Pool().QueryRow(ctx, "select indisvalid from pg_index where indexrelid = 'claims_architect'::regclass").Scan(&valid); err != nil || !valid {
		t.Fatalf("claims_architect valid=%v: %v", valid, err)
	}
}

func TestEachLockRecordsWaitAndHold(t *testing.T) {
	t.Run("fact_turn/shared", func(t *testing.T) { testFactGateRecordsWaitAndHold(t, false) })
	t.Run("fact_turn/exclusive", func(t *testing.T) { testFactGateRecordsWaitAndHold(t, true) })
	t.Run("pause_issue", testPauseLockRecordsWaitAndHold)
	t.Run("leader", testLeaderLockRecordsWaitAndHold)
	t.Run("leader_opening", testLeaderOpeningRecordsWaitAndHold)
	t.Run("leader_take_epoch", testTakeEpochRecordsWaitAndHold)
	t.Run("migrate_commit", func(t *testing.T) { testMigrationLockRecordsWaitAndHold(t, false) })
	t.Run("migrate_rollback", func(t *testing.T) { testMigrationLockRecordsWaitAndHold(t, true) })
}

func testFactGateRecordsWaitAndHold(t *testing.T, exclusive bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	obs := metricstest.NewLockObserver(testProject, "fact_turn")
	st := openObservedStore(t, emptyDatabase(t), obs)
	pool := st.Pool()
	// A shared waiter meets an exclusive holder; an exclusive waiter meets a
	// shared holder. There is no SQL lock for this in-process gate.
	release, err := pool.FactGate(ctx, !exclusive)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	type result struct {
		release func()
		err     error
	}
	answered := make(chan result, 1)
	go func() {
		next, err := pool.FactGate(ctx, exclusive)
		answered <- result{next, err}
	}()
	blocked := func() bool { return pool.FactGateWaiting() == 1 }
	testwait.WithinPolling(t, 3*time.Second, testwait.Poll, "one fact gate waiter", blocked)
	heldWait := obs.AssertBlockedGrowth(t, lockSeriesDelay, blocked, 1, 0)
	release()
	got := <-answered
	if got.err != nil {
		t.Fatal(got.err)
	}
	defer got.release()
	open := obs.AssertCounts(t, 2, 1)
	if open.Wait < heldWait.Wait || open.Hold < lockSeriesDelay.Seconds() {
		t.Fatalf("held wait=%g, open metrics=%+v; want the wait preserved and the first hold >= %s", heldWait.Wait, open, lockSeriesDelay)
	}
	if !exclusive {
		// A second shared take must fit while the observed shared take still
		// holds. Merely waiting behind an exclusive holder would not prove mode.
		peerCtx, stop := context.WithTimeout(ctx, time.Second)
		defer stop()
		peer, err := pool.FactGate(peerCtx, false)
		if err != nil {
			t.Fatalf("another shared take while the first is held: %v", err)
		}
		defer peer()
		obs.AssertCounts(t, 3, 1)
		peer()
	}
	got.release()
	got.release()
	if exclusive {
		obs.AssertCounts(t, 2, 2)
	} else {
		obs.AssertCounts(t, 3, 3)
	}
}

func TestAReentrantTakeCountsOneHold(t *testing.T) {
	for _, rollback := range []bool{false, true} {
		name := "commit"
		if rollback {
			name = "rollback"
		}
		t.Run(name, func(t *testing.T) {
			obs := &lockRecorder{}
			st := openObservedStore(t, emptyDatabase(t), obs)
			err := Transact(context.Background(), st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				for range 2 {
					if err := LockIssueForPause(ctx, tx, "LEGION-1"); err != nil {
						return err
					}
				}
				requireLockCounts(t, obs, "pause_issue", 1, 0)
				if rollback {
					return errLockSeriesRollback
				}
				return nil
			})
			if (!rollback && err != nil) || (rollback && !errors.Is(err, errLockSeriesRollback)) {
				t.Fatalf("transaction = %v, rollback=%v", err, rollback)
			}
			requireLockCounts(t, obs, "pause_issue", 1, 1)
		})
	}
}

func TestJoinedReleaseKeepsTheHoldUntilTheOuterTransactionEnds(t *testing.T) {
	obs := &lockRecorder{}
	st := openObservedStore(t, emptyDatabase(t), obs)
	err := Transact(context.Background(), st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			return LockIssueForPause(ctx, tx, "LEGION-1")
		}); err != nil {
			return err
		}
		if held, err := pauseKeyHeld(ctx, tx); err != nil || !held {
			return fmt.Errorf("after RELEASE SAVEPOINT PostgreSQL holds the key=%t: %v", held, err)
		}
		requireLockCounts(t, obs, "pause_issue", 1, 0)
		if err := LockIssueForPause(ctx, tx, "LEGION-1"); err != nil {
			return err
		}
		requireLockCounts(t, obs, "pause_issue", 1, 0)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	requireLockCounts(t, obs, "pause_issue", 1, 1)
}

func pauseKeyHeld(ctx context.Context, tx pgx.Tx) (bool, error) {
	var held bool
	err := tx.QueryRow(ctx, `select exists(select 1 from pg_locks where pid = pg_backend_pid()
		and locktype = 'advisory' and granted and objsubid = 2
		and classid::bigint = (hashtext('legion.pause.issue')::bigint & 4294967295)
		and objid::bigint = (hashtext('LEGION-1')::bigint & 4294967295))`).Scan(&held)
	return held, err
}

func TestJoinedRollbackReleasesItsLockObservation(t *testing.T) {
	for _, outerTakesFirst := range []bool{true, false} {
		name := "new_inner_key_then_outer_reacquires"
		if outerTakesFirst {
			name = "inner_reentry_keeps_outer_hold"
		}
		t.Run(name, func(t *testing.T) {
			obs := &lockRecorder{}
			st := openObservedStore(t, emptyDatabase(t), obs)
			err := Transact(context.Background(), st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				if outerTakesFirst {
					if err := LockIssueForPause(ctx, tx, "LEGION-1"); err != nil {
						return err
					}
				}
				err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
					if err := LockIssueForPause(ctx, tx, "LEGION-1"); err != nil {
						return err
					}
					requireLockCounts(t, obs, "pause_issue", 1, 0)
					return errLockSeriesRollback
				})
				if !errors.Is(err, errLockSeriesRollback) {
					return fmt.Errorf("joined rollback: %w", err)
				}
				held, err := pauseKeyHeld(ctx, tx)
				if err != nil {
					return err
				}
				if held != outerTakesFirst {
					return fmt.Errorf("after savepoint rollback PostgreSQL holds key=%v, want %v", held, outerTakesFirst)
				}
				if outerTakesFirst {
					requireLockCounts(t, obs, "pause_issue", 1, 0)
				} else {
					requireLockCounts(t, obs, "pause_issue", 1, 1)
				}
				return LockIssueForPause(ctx, tx, "LEGION-1")
			})
			if err != nil {
				t.Fatal(err)
			}
			if outerTakesFirst {
				requireLockCounts(t, obs, "pause_issue", 1, 1)
			} else {
				requireLockCounts(t, obs, "pause_issue", 2, 2)
			}
		})
	}
}

func TestLockHoldEndsBeforeCommitHooks(t *testing.T) {
	obs := &lockRecorder{}
	st := openObservedStore(t, emptyDatabase(t), obs)
	var holdsInHook int
	err := Transact(context.Background(), st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := LockIssueForPause(ctx, tx, "LEGION-1"); err != nil {
			return err
		}
		pg.OnCommit(ctx, func() {
			_, holds := obs.events("pause_issue")
			holdsInHook = len(holds)
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if holdsInHook != 1 {
		t.Fatalf("commit hook observed %d ended holds, want 1", holdsInHook)
	}
}

func TestFactGateHoldEndsAfterOnCommitBeforeRelease(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	obs := &lockRecorder{}
	st := openObservedStore(t, migratedStoreTemplate.Clone(t, "legion_lock_series"), obs)
	var before, after, barrierInHook int
	var hookBegan time.Time
	err := TransactScoped(ctx, st.Pool(), "test gate timing", treelock.Exclusive(), func(ctx context.Context, _ pgx.Tx) error {
		pg.OnCommitBeforeRelease(ctx, func() {
			_, gate := obs.events("fact_turn")
			_, barrier := obs.events("barrier")
			before, barrierInHook = len(gate), len(barrier)
			hookBegan = time.Now()
			time.Sleep(lockSeriesDelay)
		})
		pg.OnCommit(ctx, func() {
			_, holds := obs.events("fact_turn")
			after = len(holds)
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if hookBegan.IsZero() || before != 0 || barrierInHook != 1 || after != 1 {
		t.Fatalf("holds at hooks: before release gate=%d barrier=%d, ordinary hook gate=%d; want 0, 1, 1", before, barrierInHook, after)
	}
	requireLockCounts(t, obs, "fact_turn", 1, 1)
	_, holds := obs.events("fact_turn")
	if holds[0].duration < lockSeriesDelay {
		t.Fatalf("fact gate hold %s omitted the %s before-release hook", holds[0].duration, lockSeriesDelay)
	}
}

func TestPoolStatTracksAnOpenTransaction(t *testing.T) {
	ctx := pg.InClass(context.Background(), pg.ClassAPI)
	st := emptyStore(t)
	pool := st.PG()
	before := pool.Stat().AcquiredConns()
	classBefore := pool.ClassCounts()[pg.ClassAPI]
	tx, err := st.Pool().BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if got := pool.Stat().AcquiredConns(); got != before+1 {
		t.Fatalf("open transaction: acquired=%d, before=%d", got, before)
	}
	if got := pool.ClassCounts()[pg.ClassAPI]; got.InUse != classBefore.InUse+1 || got.Wait.Count != classBefore.Wait.Count+1 {
		t.Fatalf("open transaction: API class=%+v, before=%+v", got, classBefore)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if got := pool.Stat().AcquiredConns(); got != before {
		t.Fatalf("after rollback: acquired=%d, before=%d", got, before)
	}
	if got := pool.ClassCounts()[pg.ClassAPI]; got.InUse != classBefore.InUse || got.Wait.Count != classBefore.Wait.Count+1 {
		t.Fatalf("after rollback: API class=%+v, before=%+v", got, classBefore)
	}
}
