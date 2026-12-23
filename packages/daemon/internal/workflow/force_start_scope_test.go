package workflow

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

func TestForceStartScopeDiscardsTentativeFactMemoryBeforeOuterSettlement(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Admitted)
	before := issueOf(t, pool, engine, root.Key)
	refused := errors.New("the initial role is missing")
	hook := false
	if err := store.TransactScoped(t.Context(), testpg.ForProject(pool), "apply and refuse a tentative Force start", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		outer := engine.OpenFact(ctx)
		err := pg.Savepoint(outer, tx, func(ctx context.Context, tx pgx.Tx) error {
			return engine.StartTargetFact(ctx, tx, root.Key, func(ctx context.Context, tx pgx.Tx) error {
				changed := before
				changed.Title = "tentative title"
				if err := engine.WriteIssue(ctx, tx, changed); err != nil {
					return err
				}
				runs, _ := factRunsOf(ctx)
				runs.ends[runAt{issue: root.Key, generation: root.Generation, place: record.StepPlace{Kind: record.PlaceStep, Place: 1}}] = stepStopped
				runs.unrested = append(runs.unrested, root.Key)
				pg.OnCommit(ctx, func() { hook = true })
				return refused
			}, nil)
		})
		if !errors.Is(err, refused) {
			t.Fatalf("tentative refusal = %v", err)
		}
		if len(record.IssuesWritten(outer)) != 0 || record.RecordsWritten(outer) {
			t.Fatal("rolled-back start leaked issue-write marks")
		}
		runs, _ := factRunsOf(outer)
		if len(runs.ends) != 0 || len(runs.unrested) != 0 {
			t.Fatal("rolled-back start leaked run-end bookkeeping")
		}
		return engine.SettleFact(outer, tx)
	}); err != nil {
		t.Fatal(err)
	}
	if hook || !reflect.DeepEqual(issueOf(t, pool, engine, root.Key), before) {
		t.Fatal("outer settlement committed a tentative row or hook")
	}
}

func TestForceStartScopeStartsOnlyTheTargetAndLeavesHeldParentsAndWaiters(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Admitted)
	const target, parent, waiter = "LEGION-951", "LEGION-952", "LEGION-953"
	for _, key := range []string{target, parent, waiter} {
		recordedAt(t, pool, key, root.Key)
	}
	seedStepsPlan(t, pool, target, 1, "implementer", "reviewer")
	seedStepsPlan(t, pool, parent, 1, "implementer", "reviewer")
	seedKeyed(t, pool, waiter, 1,
		keyedTask{id: "h", steps: []string{"implementer:k"}, state: record.TaskRunning, place: stepPlace(1)},
		keyedTask{id: "w", steps: []string{"implementer:k"}, state: record.TaskWaiting},
		keyedTask{id: "z", steps: []string{"reviewer"}, needs: []string{"h", "w"}, state: record.TaskWaiting})
	coreWait(t, pool, engine, waiter, "w", stepPlace(1), claim.RoleImplementer)
	seedRecord(t, pool, func(tx pgx.Tx) error {
		p := issueOf(t, pool, engine, parent)
		p.Phase, p.Status, p.DispatchStatus, p.Hold = phase.Held, "retro", "retro", &record.Hold{From: phase.Retro, Reason: record.HoldForChildren}
		if err := engine.store.PutStanding(t.Context(), tx, p, record.PhaseCopy{Phase: p.Phase, Hold: p.Hold}); err != nil {
			return err
		}
		task, err := recordtest.TaskOf(t.Context(), tx, engine.store, parent, 1, "a")
		if err != nil {
			return err
		}
		if err := engine.store.MoveTask(t.Context(), tx, task, record.TaskPlace{Kind: record.PlaceRetro}, record.TaskRunning); err != nil {
			return err
		}
		if err := engine.store.HoldTask(t.Context(), tx, task, record.HoldForChildren); err != nil {
			return err
		}
		// Free the agent without settling a fact. Its wait is ready but still belongs to the
		// core, so a settle of the waiter can start it.
		holder, err := recordtest.TaskOf(t.Context(), tx, engine.store, waiter, 1, "h")
		if err != nil {
			return err
		}
		return engine.store.MoveTask(t.Context(), tx, holder, stepPlace(1), record.TaskDone)
	})
	beforeParent, beforeWaiter := issueOf(t, pool, engine, parent), tasksOf(t, pool, engine, waiter)
	verified := false
	factTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		return pg.Savepoint(ctx, tx, func(ctx context.Context, tx pgx.Tx) error {
			return engine.StartTargetFact(ctx, tx, target, func(ctx context.Context, tx pgx.Tx) error {
				issue, err := engine.store.Issue(ctx, tx, target)
				if err != nil {
					return err
				}
				return engine.StartFirstPhase(ctx, tx, *issue, nil)
			}, func(ctx context.Context, tx pgx.Tx) error {
				queued, err := engine.store.InitialStartQueued(ctx, tx, target, 1)
				if err != nil {
					return err
				}
				if !queued {
					t.Fatal("the first task and its entry must be queued before the Force start decision")
				}
				verified = true
				return nil
			})
		})
	})
	if !verified {
		t.Fatal("Force start did not verify its queued task")
	}
	if starts := roleStartsOf(t, pool, target, claim.RoleImplementer); len(starts) != 1 || starts[0].OwedEffect == 0 {
		t.Fatalf("target's first task starts = %+v, want one start owed by the workflow core", starts)
	}
	if !reflect.DeepEqual(issueOf(t, pool, engine, parent), beforeParent) || len(roleStartsOf(t, pool, parent, claim.RoleImplementer)) != 0 {
		t.Fatal("target-only settlement started an unrelated held parent's retro")
	}
	if !reflect.DeepEqual(tasksOf(t, pool, engine, waiter), beforeWaiter) || len(roleStartsOf(t, pool, waiter, claim.RoleImplementer)) != 0 {
		t.Fatal("target-only settlement handed an agent to an unrelated waiter")
	}
	factTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		return engine.store.DeleteHandover(ctx, tx, waiter)
	})
	assertWaits(t, tasksOf(t, pool, engine, waiter), "w", stepPlace(1), record.StepWaitNone)
	assertStartOf(t, newestStart(t, pool, waiter, claim.RoleImplementer), "w")
	if got := issueOf(t, pool, engine, parent); got.Phase != phase.Retro || got.Hold != nil {
		t.Fatalf("ordinary settlement left the parent at %s with hold %+v, want retro without a hold", got.Phase, got.Hold)
	}
}
