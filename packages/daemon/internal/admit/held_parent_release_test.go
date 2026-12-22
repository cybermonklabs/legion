package admit

import (
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func assertAwaitingTerminalRetro(t *testing.T, pool *pgxpool.Pool, key, why string) {
	t.Helper()
	got := issue(t, pool, key)
	if got.Phase != phase.AwaitingChildren || got.Hold != nil || got.ChildrenWait == nil ||
		got.ChildrenWait.Start != phase.Retro || got.ChildrenWait.Owner.Generation() != got.Generation {
		t.Fatalf("%s %s: phase %s, hold %+v, wait %+v; want its current task waiting at retro", key, why, got.Phase, got.Hold, got.ChildrenWait)
	}
	if n := phaseStarts(t, pool, key, claim.RoleImplementer, phase.Retro); n != 0 {
		t.Fatalf("%s %s started retro %d times; want none yet", key, why, n)
	}
}

func assertRetroStarted(t *testing.T, pool *pgxpool.Pool, key, why string) {
	t.Helper()
	if got := issue(t, pool, key); got.Phase != phase.Retro || got.ChildrenWait != nil || got.Hold != nil {
		t.Fatalf("%s %s: phase %s, wait %+v, hold %+v; want its retro started", key, why, got.Phase, got.ChildrenWait, got.Hold)
	}
	if n := phaseStarts(t, pool, key, claim.RoleImplementer, phase.Retro); n != 1 {
		t.Fatalf("%s %s started its implementer in retro %d times; want once", key, why, n)
	}
}

func TestAParentHeldForItsChildrenIsReleasedWheneverNothingBeneathItIsOpen(t *testing.T) {
	t.Parallel()
	t.Run("a reparent moves the last working descendant away", func(t *testing.T) {
		pool, admission, engine := seedFinishingTree(t)
		waitForWorkingChild(t, pool, inRetro)
		assertAwaitingTerminalRetro(t, pool, inRetro, "with its child beneath it")

		apply(t, pool, admission, "reparent", intake.DispatchIssue{Key: heldBeneath, ResolvedRepo: "acme/widgets", Seq: 4, Type: "issue.updated",
			Status: "in_progress", Title: heldBeneath, Parent: finishedRoot, Rank: "C"}, engine)
		if got := issue(t, pool, heldBeneath); got.Parent == nil || *got.Parent != finishedRoot || !workflow.InWorkflow(got) {
			t.Fatalf("%s after reparenting = %#v; want it at work under %s", heldBeneath, got, finishedRoot)
		}
		assertRetroStarted(t, pool, inRetro, "after its child moved away")
	})

	t.Run("a child closes while its tree is closed", func(t *testing.T) {
		pool, admission, engine := seedFinishingTree(t)
		waitForWorkingChild(t, pool, inRetro)
		closeFinishingTree(t, pool, admission, engine)
		apply(t, pool, admission, "beneath-done", intake.DispatchIssue{Key: heldBeneath, ResolvedRepo: "acme/widgets", Seq: 4, Type: "issue.updated",
			Status: "done", Title: heldBeneath, Parent: inRetro, Rank: "C"}, engine)
		if root := issue(t, pool, finishedRoot); !root.TreeClosedAt(1) || workflow.InWorkflow(issue(t, pool, heldBeneath)) {
			t.Fatalf("want the root's tree closed after the child leaves; root = %#v", root)
		}
		spPass(t, pool, admission)
		assertAwaitingTerminalRetro(t, pool, inRetro, "while its tree is closed")

		reopenFinishingTree(t, pool, admission, engine)
		if root := issue(t, pool, finishedRoot); root.Generation != 2 {
			t.Fatalf("the reopened root = %#v; want generation 2", root)
		}
		spPass(t, pool, admission)
		assertRetroStarted(t, pool, inRetro, "once its tree runs again")
	})
}
