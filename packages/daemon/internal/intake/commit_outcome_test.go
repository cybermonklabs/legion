package intake

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

const factCommitMatch = "legion_take_exclusive"

type factFaultRig struct {
	direct  *pgxpool.Pool
	faulted *pgxpool.Pool
	counted *store.Pool
	fault   *testdb.CommitFault
}

func newFactFaultRig(t *testing.T) *factFaultRig {
	t.Helper()
	dsn := testpg.Clone(t, "legion_intake_test")
	proxied, fault := testdb.CommitFaults(t, dsn)
	rig := &factFaultRig{direct: openFactPool(t, dsn), faulted: openFactPool(t, proxied), fault: fault}
	rig.counted = testpg.ForProject(rig.faulted).(*store.Pool)
	createWrites(t, rig.direct)
	return rig
}

func openFactPool(t *testing.T, dsn string) *pgxpool.Pool {
	t.Helper()
	pool, err := pgxpool.New(context.Background(), dsn)
	if err != nil {
		t.Fatalf("open a pool: %v", err)
	}
	t.Cleanup(pool.Close)
	return pool
}

func hooked(ran *atomic.Int32) Handler {
	return handlerFunc(func(ctx context.Context, tx pgx.Tx, fact Fact) (Result, error) {
		if _, err := writeHandler("first", nil).Apply(ctx, tx, fact); err != nil {
			return Result{}, err
		}
		pg.OnCommit(ctx, func() { ran.Add(1) })
		return Result{}, nil
	})
}

type applied struct {
	result Result
	err    error
}

func (r *factFaultRig) apply(ctx context.Context, eventID string, ran *atomic.Int32) <-chan applied {
	done := make(chan applied, 1)
	go func() {
		result, err := ApplyFact(ctx, r.counted, "dispatch", eventID, DispatchIssue{Key: "LEGION-208"}, hooked(ran))
		done <- applied{result: result, err: err}
	}()
	return done
}

func waitApplied(t *testing.T, done <-chan applied) applied {
	t.Helper()
	select {
	case got := <-done:
		return got
	case <-time.After(testwait.Bounded(t, time.Minute, time.Second)):
		t.Fatal("ApplyFact did not return")
		return applied{}
	}
}

func cancelWhileCommitting(t *testing.T, done <-chan applied, cancel context.CancelFunc) applied {
	t.Helper()
	select {
	case got := <-done:
		t.Fatalf("ApplyFact returned %+v before the cancel: its commit's reply came first, so the cancel tested nothing", got)
	default:
	}
	cancel()
	return waitApplied(t, done)
}

func lostReplyAfterTheCancel(t *testing.T, eventID string, hold time.Duration) {
	rig := newFactFaultRig(t)
	var ran atomic.Int32
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	fired := rig.fault.HoldReply(factCommitMatch, hold)
	done := rig.apply(ctx, eventID, &ran)
	testdb.Met(t, fired)
	testwait.Eventually(t, "the fact's write to be visible to the observer", func() bool { return writeCount(t, rig.direct) == 1 })
	got := cancelWhileCommitting(t, done, cancel)
	switch {
	case errors.Is(got.err, pg.ErrCommitOutcomeUnknown) && errors.Is(got.err, context.DeadlineExceeded):
		testwait.Eventually(t, "the hook of the fact whose outcome read ran out of time to run once the store says it committed", func() bool { return ran.Load() == 1 })
	case got.err != nil:
		t.Errorf("the fact whose commit landed = %v, want nil or an outcome read that ran out of time", got.err)
	}
	if n := ran.Load(); n != 1 {
		t.Errorf("the fact's hook ran %d times, want once: its commit landed", n)
	}

	retry, err := ApplyFact(context.Background(), rig.counted, "dispatch", eventID, DispatchIssue{Key: "LEGION-208"}, hooked(&ran))
	if err != nil {
		t.Fatalf("the retry = %v, want nil", err)
	}
	if !retry.Duplicate {
		t.Errorf("the retry = %+v, want a duplicate: the fact committed", retry)
	}
	if n := ran.Load(); n != 1 {
		t.Errorf("the hook ran %d times after the retry, want still once", n)
	}
	if n := writeCount(t, rig.direct); n != 1 {
		t.Errorf("%d writes committed, want the fact's one", n)
	}
}

//nolint:paralleltest // its cancel has to land inside the commit reply's 300 ms hold, a margin the load of tests beside it can eat.
func TestAFactWhoseCommitReplyComesAfterTheCancelIsAppliedAndRunsItsHooks(t *testing.T) {
	lostReplyAfterTheCancel(t, "event-reply-after-the-cancel", 300*time.Millisecond)
}

func TestAFactWhoseCommitReplyNeverComesIsReadAsApplied(t *testing.T) {
	t.Parallel()
	lostReplyAfterTheCancel(t, "event-reply-never-comes", time.Hour)
}

func TestAFactCutBeforeItsCommitRunsNoHookAndItsRetryApplies(t *testing.T) {
	t.Parallel()
	rig := newFactFaultRig(t)
	var ran atomic.Int32

	fired := rig.fault.Cut(factCommitMatch, testdb.CutBeforeCommit)
	done := rig.apply(context.Background(), "event-cut-before-commit", &ran)
	testdb.Met(t, fired)
	got := waitApplied(t, done)
	if got.err == nil {
		t.Errorf("the fact whose commit never reached the server = %+v, want an error", got.result)
	}
	if n := ran.Load(); n != 0 {
		t.Errorf("the fact's hook ran %d times, want none: nothing committed", n)
	}
	if n := writeCount(t, rig.direct); n != 0 {
		t.Errorf("%d writes committed, want none", n)
	}

	retry, err := ApplyFact(context.Background(), rig.counted, "dispatch", "event-cut-before-commit", DispatchIssue{Key: "LEGION-208"}, hooked(&ran))
	if err != nil {
		t.Fatalf("the retry = %v, want nil", err)
	}
	if retry.Duplicate {
		t.Errorf("the retry = %+v, want it applied: the first never committed", retry)
	}
	if n := ran.Load(); n != 1 {
		t.Errorf("the hook ran %d times after the retry, want once", n)
	}
	if n := writeCount(t, rig.direct); n != 1 {
		t.Errorf("%d writes committed after the retry, want one", n)
	}
}

type pendingProcessStart struct {
	settle func(context.Context) error
}

func (*pendingProcessStart) Error() string { return "process start is pending" }

func (p *pendingProcessStart) SettleProcessStart(ctx context.Context) error {
	return p.settle(ctx)
}

func TestApplyFactSettlesAnOwnedProcessStartAndCommitsOnce(t *testing.T) {
	t.Parallel()
	raw := migratedPool(t)
	createWrites(t, raw)
	pool := testpg.ForProject(raw)
	const source, eventID = "dispatch", "pending-process-start"
	fact := DispatchIssue{Key: "LEGION-208"}
	var commits atomic.Int32
	var attempts, settlements int
	pending := &pendingProcessStart{settle: func(ctx context.Context) error {
		settlements++
		if pg.CommitScoped(ctx) {
			t.Error("the process settled inside a write transaction")
		}
		if writes := writeCount(t, raw); writes != 0 {
			t.Errorf("before settling the process, %d committed writes, want 0", writes)
		}
		return nil
	}}
	handle := handlerFunc(func(ctx context.Context, tx pgx.Tx, got Fact) (Result, error) {
		attempts++
		if issue, ok := got.(DispatchIssue); !ok || issue.Key != fact.Key {
			t.Errorf("attempt %d received %+v, want the original fact for %s", attempts, got, fact.Key)
		}
		if _, err := hooked(&commits).Apply(ctx, tx, got); err != nil {
			return Result{}, err
		}
		if settlements == 0 {
			return Result{}, pending
		}
		return Result{}, nil
	})
	got, err := ApplyFact(t.Context(), pool, source, eventID, fact, handle)
	if err != nil || got.Duplicate {
		t.Fatalf("ApplyFact = %+v, %v, want the original event applied", got, err)
	}
	again, err := ApplyFact(t.Context(), pool, source, eventID, fact, handle)
	if err != nil || !again.Duplicate {
		t.Fatalf("replaying the same event = %+v, %v, want a duplicate", again, err)
	}
	if writes := writeCount(t, raw); attempts != 2 || settlements != 1 || writes != 1 || commits.Load() != 1 {
		t.Errorf("attempts=%d settlements=%d writes=%d commit hooks=%d, want 2, 1, 1, 1", attempts, settlements, writes, commits.Load())
	}
}

func TestApplyFactReturnsThePendingProcessToTheTransactionOwner(t *testing.T) {
	t.Parallel()
	pool := testpg.ForProject(migratedPool(t))
	pending := &pendingProcessStart{settle: func(context.Context) error {
		t.Error("ApplyFact tried to settle a process from a joined transaction")
		return errors.New("cannot settle inside the transaction")
	}}
	handle := handlerFunc(func(context.Context, pgx.Tx, Fact) (Result, error) {
		return Result{}, pending
	})
	err := store.TransactScoped(t.Context(), pool, "own the pending intake fact", treelock.Exclusive(), func(ctx context.Context, _ pgx.Tx) error {
		_, err := ApplyFact(ctx, pool, "dispatch", "joined-start", DispatchIssue{Key: "LEGION-208"}, handle)
		if !errors.Is(err, pending) {
			t.Errorf("inside the outer transaction ApplyFact returned %v, want the same pending error", err)
		}
		return err
	})
	if !errors.Is(err, pending) {
		t.Errorf("the transaction returned %v, want the pending error", err)
	}
}

func TestApplyFactPreservesAnOwnedProcessSettlementError(t *testing.T) {
	t.Parallel()
	pool := testpg.ForProject(migratedPool(t))
	refused := errors.New("the process could not settle")
	pending := &pendingProcessStart{settle: func(context.Context) error { return refused }}
	var attempts int
	handle := handlerFunc(func(context.Context, pgx.Tx, Fact) (Result, error) {
		attempts++
		return Result{}, pending
	})
	_, err := ApplyFact(t.Context(), pool, "dispatch", "refused-settlement", DispatchIssue{Key: "LEGION-208"}, handle)
	if err != refused || attempts != 1 {
		t.Errorf("ApplyFact tried %d times and returned %v, want one attempt and the settlement error", attempts, err)
	}
}

func TestAFactWhoseOutcomeTheStoreCannotSayRunsItsHooksOnceItCan(t *testing.T) {
	t.Parallel()
	rig := newFactFaultRig(t)
	var ran atomic.Int32

	fired := rig.fault.Cut(factCommitMatch, testdb.CutAfterCommitRefusing)
	done := rig.apply(context.Background(), "event-outcome-unknown", &ran)
	testdb.Met(t, fired)
	got := waitApplied(t, done)
	if !errors.Is(got.err, pg.ErrCommitOutcomeUnknown) {
		t.Fatalf("the fact whose commit landed while the store refused = %v, want pg.ErrCommitOutcomeUnknown", got.err)
	}
	if n := ran.Load(); n != 0 {
		t.Fatalf("the fact's hook ran %d times before the store could say it committed, want none", n)
	}
	if _, err := ApplyFact(context.Background(), rig.counted, "dispatch", "event-outcome-unknown", DispatchIssue{Key: "LEGION-208"}, hooked(&ran)); err == nil {
		t.Fatal("the retry while the store refuses = nil, want an error")
	}

	rig.fault.Refuse(false)
	testwait.Eventually(t, "the fact's hook to run once the store says it committed", func() bool { return ran.Load() == 1 })
	retry, err := ApplyFact(context.Background(), rig.counted, "dispatch", "event-outcome-unknown", DispatchIssue{Key: "LEGION-208"}, hooked(&ran))
	if err != nil {
		t.Fatalf("the retry once the store answers = %v, want nil", err)
	}
	if !retry.Duplicate {
		t.Errorf("the retry = %+v, want a duplicate: the fact committed", retry)
	}
	if n := ran.Load(); n != 1 {
		t.Errorf("the hook ran %d times after the retry, want still once", n)
	}
	if n := writeCount(t, rig.direct); n != 1 {
		t.Errorf("%d writes committed, want the fact's one", n)
	}
}

func TestAFactWhoseOutcomeIsUnknownRunsItsUncertaintyHooksBeforeItHandsItsTurnOn(t *testing.T) {
	t.Parallel()
	rig := newFactFaultRig(t)
	pool := rig.counted
	var ran, unsure atomic.Int32
	var heldTurn atomic.Bool
	handler := handlerFunc(func(ctx context.Context, tx pgx.Tx, fact Fact) (Result, error) {
		if _, err := hooked(&ran).Apply(ctx, tx, fact); err != nil {
			return Result{}, err
		}
		pg.OnCommitOutcomeUnknown(ctx, func() {
			unsure.Add(1)
			taking, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
			defer cancel()
			release, err := pool.FactGate(taking, true)
			if err == nil {
				release()
			}
			heldTurn.Store(err != nil)
		})

		return Result{}, nil
	})

	fired := rig.fault.Cut(factCommitMatch, testdb.CutAfterCommitRefusing)
	_, err := ApplyFact(context.Background(), pool, "dispatch", "event-outcome-unknown", DispatchIssue{Key: "LEGION-208"}, handler)
	testdb.Met(t, fired)
	if !errors.Is(err, pg.ErrCommitOutcomeUnknown) {
		t.Fatalf("the fact whose commit landed while the store refused = %v, want pg.ErrCommitOutcomeUnknown", err)
	}
	if n := unsure.Load(); n != 1 {
		t.Fatalf("the fact's uncertainty hook ran %d times before ApplyFact returned, want once", n)
	}
	if !heldTurn.Load() {
		t.Fatal("the fact's uncertainty hook ran after the fact handed its turn on, want it run while the fact holds the turn")
	}
	taking, cancel := context.WithTimeout(context.Background(), testwait.Bounded(t, 10*time.Second, time.Second))
	defer cancel()
	release, err := pool.FactGate(taking, true)
	if err != nil {
		t.Fatalf("the next fact's turn after ApplyFact returned: %v, want it free while the store cannot say the outcome", err)
	}
	release()
	if n := ran.Load(); n != 0 {
		t.Fatalf("the fact's commit hook ran %d times before the store could say it committed, want none", n)
	}

	rig.fault.Refuse(false)
	testwait.Eventually(t, "the fact's commit hook to run once the store says it committed", func() bool { return ran.Load() == 1 })
	if n := unsure.Load(); n != 1 {
		t.Errorf("the fact's uncertainty hook ran %d times once the store answered, want still once", n)
	}
}
