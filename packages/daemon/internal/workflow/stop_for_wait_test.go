package workflow

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// An open Dispatch child of a started parent stops the phase under way. It holds the start the
// tester's pass raises, and the parent moves into awaiting_children holding it, and the admission
// pass's stop of a parent in the middle of its phase moves it too. At admitted, the architect's
// own phase, the stop moves no parent, since an open child holds no first phase of a started
// parent (record.OpenChildHolds).
func TestAnOpenChildHoldsTheTestersPassAndStopsAParentInItsPhase(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := New(record.NewStore(), Config{
		Project: "LEGION", Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour,
		ProductionCheckRole: claim.RoleTester, ReviewAppLogin: testReviewApp, Repositories: testRepositories,
		Clock: func() time.Time { return cwAt },
	}, nil, testCore)
	t.Run("the tester's pass", func(t *testing.T) {
		const key, child, number = "LEGION-600", "LEGION-900", 600
		cwSeedParent(t, pool, key, phase.Testing, number)
		seedMirrorChild(t, pool, child, "todo", key)

		cwTransition(t, pool, engine, key, TriggerTesterPassed, phase.Reviewing,
			record.PhaseRow{Issue: key, Role: claim.RoleTester, Summary: "the checks passed", Verdict: "pass"}, "")

		got := storedIssue(t, pool, key)
		if got.Phase != phase.AwaitingChildren || got.ChildrenWait == nil || got.ChildrenWait.Start != phase.Reviewing {
			t.Fatalf("%s = phase %s, held start %+v; want awaiting_children holding reviewing, since %s is open",
				key, got.Phase, got.ChildrenWait, child)
		}
		if told := noticesOfKind(t, pool, key, AwaitingChildrenNoticeKind); len(told) != 1 {
			t.Fatalf("awaiting-children notices of %s = %+v, want one", key, told)
		}
	})
	t.Run("the admission pass's stop", func(t *testing.T) {
		implementing := cwSeedParent(t, pool, "LEGION-620", phase.Implementing, 620)
		admitted := cwSeedParent(t, pool, "LEGION-640", phase.Admitted, 640)
		open := []record.OpenChild{{Key: "LEGION-960", Status: "todo"}}
		moved := map[string]bool{}
		if err := store.TransactScoped(engine.OpenFact(t.Context()), testpg.ForProject(pool), "the test's fact", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
			for _, parent := range []record.Issue{implementing, admitted} {
				stopped, err := engine.StopForChildren(ctx, tx, parent, open, nil)
				if err != nil {
					return err
				}
				moved[parent.Key] = stopped
			}
			return engine.SettleFact(ctx, tx)
		}); err != nil {
			t.Fatalf("the stops: %v", err)
		}
		if moved[admitted.Key] || storedIssue(t, pool, admitted.Key).Phase != phase.Admitted {
			t.Fatalf("the stop of %s at admitted moved it, want it left: no open child holds a first phase", admitted.Key)
		}
		if got := storedIssue(t, pool, implementing.Key); !moved[implementing.Key] || got.Phase != phase.AwaitingChildren {
			t.Fatalf("the stop of %s in implementing moved it %t, phase %s; want a move into awaiting_children",
				implementing.Key, moved[implementing.Key], got.Phase)
		}
	})
}
