package intake

// The commit-outcome rows of commit_outcome_test.go, for a fact that runs under its tree's key:
// the faulted pool's proxy holds or cuts the commit of the transaction that takes the tree scope
// (legion_take_trees), so the fact runs shared, and the rows hold what the runner must keep there:
// a state change and its outbox row commit together and once, and a commit whose outcome the store
// cannot say is never run again as a fallback.

import (
	"context"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// treeCommitMatch is the SQL a fact's transaction sends when it takes its tree's key, which each
// fault of these rows is armed on.
const treeCommitMatch = "legion_take_trees"

// treeFactIssue is the recorded issue the rows' facts name, a tree of its own.
const treeFactIssue = "LEGION-208"

// treeFact is the rows' fact: an update of treeFactIssue at work that carries the legion label,
// which takes its tree's key (ScopeOf; an update without the label runs exclusive).
var treeFact = DispatchIssue{Key: treeFactIssue, Status: "in_progress", HandedOver: true}

// newTreeFactFaultRig is newFactFaultRig with treeFactIssue recorded, so a fact naming it takes
// its tree's key and runs shared.
func newTreeFactFaultRig(t *testing.T) *factFaultRig {
	t.Helper()
	rig := newFactFaultRig(t)
	if _, err := rig.direct.Exec(context.Background(), `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		values ($1, $1, $2, 'test', 'implementing', 1, 'in_progress', 'A', 1)`, treeFactIssue, testpg.Project); err != nil {
		t.Fatalf("record %s: %v", treeFactIssue, err)
	}
	return rig
}

// takenKinds records the kind of each take that acquired, until the test ends. The hook is the
// process's, so a test that calls it is not parallel.
func takenKinds(t *testing.T) func() []treelock.Kind {
	t.Helper()
	var mu sync.Mutex
	var kinds []treelock.Kind
	restore := treelock.UseHooks(treelock.Hooks{AfterTake: func(_ context.Context, scope treelock.Scope, _ []string) error {
		mu.Lock()
		defer mu.Unlock()
		kinds = append(kinds, scope.Kind)
		return nil
	}})
	t.Cleanup(restore)
	return func() []treelock.Kind {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(kinds)
	}
}

// stateAndOutbox is a fact's one handler: a state change (a row of intake_test_writes) and the
// outbox row it owes, both in the fact's transaction, and a hook that counts in ran. ran counts the
// handler's runs too, in runs.
func stateAndOutbox(ran, runs *atomic.Int32) Handler {
	return handlerFunc(func(ctx context.Context, tx pgx.Tx, fact Fact) (Result, error) {
		runs.Add(1)
		if _, err := writeHandler("state", nil).Apply(ctx, tx, fact); err != nil {
			return Result{}, err
		}
		row, err := record.NewOutboxRow(treeFactIssue, record.ControllerNotice{Kind: record.TodoNotice}, record.TodoHeldAt)
		if err != nil {
			return Result{}, err
		}
		if err := record.NewStore().Enqueue(ctx, tx, row); err != nil {
			return Result{}, err
		}
		pg.OnCommit(ctx, func() { ran.Add(1) })
		return Result{}, nil
	})
}

// outboxCount is the outbox rows of treeFactIssue that committed.
func outboxCount(t *testing.T, rig *factFaultRig) int {
	t.Helper()
	var n int
	if err := rig.direct.QueryRow(context.Background(), `select count(*) from outbox where issue = $1`, treeFactIssue).Scan(&n); err != nil {
		t.Fatalf("count the outbox rows: %v", err)
	}
	return n
}

// A fact of a recorded tree changes state and enqueues the outbox row it owes in one transaction
// under its tree's key. Cut before its commit reaches the server, neither commits and its retry
// commits both, once; with its commit's reply lost after it landed, it is read as applied, its
// retry is a duplicate, and one of each committed. The control enqueues the outbox row in a
// transaction of its own from the handler: the cut fact then leaves an outbox row with no state
// change, the retry adds a second, and the test fails on the counts.
func TestAStateChangeAndItsOutboxRowCommitTogetherOnce(t *testing.T) {
	// Not parallel: treelock.UseHooks sets the process's one hook.
	t.Run("cut before the commit", func(t *testing.T) {
		rig := newTreeFactFaultRig(t)
		kinds := takenKinds(t)
		var ran, runs atomic.Int32
		fired := rig.fault.Cut(treeCommitMatch, testdb.CutBeforeCommit)
		done := make(chan error, 1)
		go func() {
			_, err := ApplyFact(context.Background(), rig.counted, "dispatch", "event-tree-cut", treeFact, stateAndOutbox(&ran, &runs))
			done <- err
		}()
		testdb.Met(t, fired)
		if err := <-done; err == nil {
			t.Fatal("the fact whose commit never reached the server = nil, want an error")
		}
		if w, o := writeCount(t, rig.direct), outboxCount(t, rig); w != 0 || o != 0 {
			t.Fatalf("after the cut, %d state changes and %d outbox rows committed, want neither", w, o)
		}
		if _, err := ApplyFact(context.Background(), rig.counted, "dispatch", "event-tree-cut", treeFact, stateAndOutbox(&ran, &runs)); err != nil {
			t.Fatalf("the retry = %v, want nil", err)
		}
		if w, o, hooks := writeCount(t, rig.direct), outboxCount(t, rig), ran.Load(); w != 1 || o != 1 || hooks != 1 {
			t.Fatalf("after the retry, %d state changes, %d outbox rows and %d hooks, want one of each", w, o, hooks)
		}
		if got := kinds(); !slices.Equal(got, []treelock.Kind{treelock.KindTrees, treelock.KindTrees}) {
			t.Fatalf("the takes that acquired = %v, want the tree's key for the fact and its retry", got)
		}
	})
	t.Run("the reply lost after the commit landed", func(t *testing.T) {
		rig := newTreeFactFaultRig(t)
		kinds := takenKinds(t)
		var ran, runs atomic.Int32
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		fired := rig.fault.HoldReply(treeCommitMatch, time.Hour)
		done := make(chan error, 1)
		go func() {
			_, err := ApplyFact(ctx, rig.counted, "dispatch", "event-tree-lost-reply", treeFact, stateAndOutbox(&ran, &runs))
			done <- err
		}()
		testdb.Met(t, fired)
		testwait.Eventually(t, "the fact's state change to be visible", func() bool { return writeCount(t, rig.direct) == 1 })
		cancel()
		if err := <-done; err != nil {
			t.Fatalf("the fact whose commit landed = %v, want nil", err)
		}
		retry, err := ApplyFact(context.Background(), rig.counted, "dispatch", "event-tree-lost-reply", treeFact, stateAndOutbox(&ran, &runs))
		if err != nil || !retry.Duplicate {
			t.Fatalf("the retry = %+v, %v, want a duplicate", retry, err)
		}
		if w, o, hooks, handled := writeCount(t, rig.direct), outboxCount(t, rig), ran.Load(), runs.Load(); w != 1 || o != 1 || hooks != 1 || handled != 1 {
			t.Fatalf("%d state changes, %d outbox rows, %d hooks and %d handler runs, want one of each", w, o, hooks, handled)
		}
		if got := kinds(); len(got) == 0 || got[0] != treelock.KindTrees {
			t.Fatalf("the takes that acquired = %v, want the fact's first under its tree's key", got)
		}
	})
}

// A fact under its tree's key whose commit landed while the store refuses every read is answered
// pg.ErrCommitOutcomeUnknown, and the runner does not run it again under the exclusive barrier:
// its handler ran once and one take acquired. Once the store answers, its hook runs once, its
// retry is a duplicate, and one state change committed. The control makes the runner treat that
// error as a fallback (the exclusive barrier next): the handler then runs twice, and the test
// fails.
func TestAnAmbiguousCommitIsNotRunAgain(t *testing.T) {
	// Not parallel: treelock.UseHooks sets the process's one hook.
	rig := newTreeFactFaultRig(t)
	kinds := takenKinds(t)
	var ran, runs atomic.Int32
	fired := rig.fault.Cut(treeCommitMatch, testdb.CutAfterCommitRefusing)
	done := make(chan error, 1)
	go func() {
		_, err := ApplyFact(context.Background(), rig.counted, "dispatch", "event-tree-ambiguous", treeFact, stateAndOutbox(&ran, &runs))
		done <- err
	}()
	testdb.Met(t, fired)
	if err := <-done; !errors.Is(err, pg.ErrCommitOutcomeUnknown) {
		t.Fatalf("the fact whose commit landed while the store refused = %v, want pg.ErrCommitOutcomeUnknown", err)
	}
	if handled, got := runs.Load(), kinds(); handled != 1 || !slices.Equal(got, []treelock.Kind{treelock.KindTrees}) {
		t.Fatalf("the handler ran %d times and the takes that acquired were %v, want one run under the tree's key: the ambiguous commit ran again", handled, got)
	}
	rig.fault.Refuse(false)
	testwait.Eventually(t, "the fact's hook to run once the store says it committed", func() bool { return ran.Load() == 1 })
	retry, err := ApplyFact(context.Background(), rig.counted, "dispatch", "event-tree-ambiguous", treeFact, stateAndOutbox(&ran, &runs))
	if err != nil || !retry.Duplicate {
		t.Fatalf("the retry once the store answers = %+v, %v, want a duplicate", retry, err)
	}
	if w, o, hooks := writeCount(t, rig.direct), outboxCount(t, rig), ran.Load(); w != 1 || o != 1 || hooks != 1 {
		t.Fatalf("%d state changes, %d outbox rows and %d hooks, want one of each", w, o, hooks)
	}
}
