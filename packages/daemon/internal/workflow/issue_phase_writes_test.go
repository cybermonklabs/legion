package workflow

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// tryInTx runs write in a transaction of its own, as a fact of engine's applies it, with the commit
// scope and the settle of the runs its writes end that factTx gives (Engine.OpenFact,
// Engine.SettleFact), and answers its error: a write that fails is rolled back, and one that does
// not is settled and committed.
func tryInTx(t *testing.T, pool *pgxpool.Pool, engine *Engine, write func(ctx context.Context, tx pgx.Tx) error) error {
	t.Helper()
	var written error
	err := store.TransactScoped(t.Context(), testpg.ForProject(pool), "the test's fact", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		ctx = engine.OpenFact(ctx)
		if written = write(ctx, tx); written != nil {
			return written
		}
		return engine.SettleFact(ctx, tx)
	})
	if written != nil {
		return written
	}
	if err != nil {
		t.Fatalf("settle and commit: %v", err)
	}
	return nil
}

// forgeTaskPlace puts task a of key's plan at generation at place, running, through the store
// alone: no write of the workflow puts it there while its issue stands elsewhere.
func forgeTaskPlace(t *testing.T, pool *pgxpool.Pool, key string, generation uint64, place record.TaskPlace) {
	t.Helper()
	seedRecord(t, pool, func(tx pgx.Tx) error {
		records := record.NewStore()
		return records.MoveTask(t.Context(), tx, storedTaskID(t, tx, records, key, generation, "a"), place, record.TaskRunning)
	})
}

// A failed claim of a role whose step the task does not stand at holds nothing and tells the
// architect why. The issue stands in implementing on the plan's implementer step; the tester's
// failure is not the failure of the worker on that step.
func TestAFailedClaimHoldsNoTaskThatRunsAnotherRolesStep(t *testing.T) {
	t.Parallel()
	t.Run("the hold of a failed claim (claimFailed) refuses a task elsewhere itself", func(t *testing.T) {
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Implementing)
		seedStepsPlan(t, pool, root.Key, 1, "implementer", "tester", "reviewer")
		seedAt(t, pool, root, phase.Implementing)
		if err := tryInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
			_, err := engine.claimFailed(ctx, tx, intake.ClaimFailed{Issue: root.Key, Role: claim.RoleTester})
			return err
		}); err != nil {
			t.Fatalf("the failed claim = %v, want no write to refuse: the tester runs no step at implementing", err)
		}
		if after := issueOf(t, pool, engine, root.Key); after.Phase != phase.Implementing || after.Hold != nil {
			t.Fatalf("%s after the failed claim stands in %s with hold %+v, want implementing and no hold", root.Key, after.Phase, after.Hold)
		}
		if notices := noticesOfKind(t, pool, root.Key, "worker-died"); len(notices) != 1 {
			t.Fatalf("the worker-died notices of %s = %d, want the one that says the tester works no step there", root.Key, len(notices))
		}
	})
}

// If this test fails because it is brittle, delete it.
// A root that leaves the workflow while the operator runs a tree under its key ends its task as
// every other leave does (leaveState): left where the status is not done, at the place it stood,
// so the phase done its record takes is the phase its task stands in.
func TestARootLeavingUnderTheOperatorsTreeEndsItsTask(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208",
		Project: "LEGION", Title: "root", Phase: phase.Admitted, Generation: 1, Status: "todo", Rank: "U", LastDispatchSeq: 1}
	seedIssue(t, pool, root)
	seedOperatorTree(t, pool, root.Tree)
	seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "reviewer")

	if err := tryInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := engine.store.Issue(ctx, tx, root.Key)
		if err != nil {
			return err
		}
		return engine.leave(ctx, tx, *issue, "backlog", "a test")
	}); err != nil {
		t.Fatalf("the leave under the operator's tree: %v", err)
	}

	if issue := issueOf(t, pool, engine, root.Key); issue.Phase != phase.Done {
		t.Fatalf("%s stands in %s after its leave, want done", root.Key, issue.Phase)
	}
	if task := taskOf(t, pool, engine, root.Key); task.State != record.TaskLeft || task.Place != (record.TaskPlace{}) {
		t.Fatalf("task a is %s at %+v after its issue left, want left at no act", task.State, task.Place)
	}
}
