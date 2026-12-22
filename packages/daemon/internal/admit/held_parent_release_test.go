package admit

import (
	"context"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// assertHeldForChildren holds that key stands held before its retro for the issues beneath it,
// with no retro started: why is the step of the case it is read after.
func assertHeldForChildren(t *testing.T, pool *pgxpool.Pool, key, why string) {
	t.Helper()
	if got := issue(t, pool, key); !record.HeldForChildren(got) {
		t.Fatalf("%s %s = %s with hold %+v, want held before its retro for its children", key, why, got.Phase, got.Hold)
	}
	if n := phaseStarts(t, pool, key, claim.RoleImplementer, phase.Retro); n != 0 {
		t.Fatalf("%s %s started its retro %d times, want none yet", key, why, n)
	}
}

// assertRetroStarted holds that key's hold before its retro ended and its retro started once:
// the issue stands in retro with no hold, and its implementer is started in retro once.
func assertRetroStarted(t *testing.T, pool *pgxpool.Pool, key, why string) {
	t.Helper()
	if got := issue(t, pool, key); got.Phase != phase.Retro || got.Hold != nil {
		t.Fatalf("%s %s = %s with hold %+v, want its retro started: nothing beneath it is in the workflow", key, why, got.Phase, got.Hold)
	}
	if n := phaseStarts(t, pool, key, claim.RoleImplementer, phase.Retro); n != 1 {
		t.Fatalf("%s %s started its implementer in retro %d times, want once", key, why, n)
	}
}

// A parent whose plan has no acceptance step is held before its retro while an issue beneath it
// is in the workflow (record.HoldForChildren), and its retro starts once nothing beneath it is.
// A leave of the last issue beneath it is one way the set empties; each row here is another,
// and none of them is a leave beneath the parent in a tree that runs:
//   - a re-parent in Dispatch moves the last issue beneath it under another issue of the tree
//     (admission's recordObservation);
//   - the last issue beneath it leaves while the tree is closed after its root's close, and a
//     person reopens the root, whose promotion runs the tree again;
//
// In each the retro starts in the fact that leaves nothing open beneath the parent in a tree
// that runs, and not before: the premise of each row is read at the step before it.
func TestAParentHeldForItsChildrenIsReleasedWheneverNothingBeneathItIsOpen(t *testing.T) {
	t.Parallel()
	t.Run("a re-parent in Dispatch moves the last issue beneath it away", func(t *testing.T) {
		pool, admission, engine := seedFinishingTree(t)
		planByOwner(t, pool, inRetro, record.TaskPlace{Kind: record.PlaceRetro})
		holdForChildren(t, pool, inRetro)
		assertHeldForChildren(t, pool, inRetro, "with "+heldBeneath+" beneath it")

		apply(t, pool, admission, "reparent", intake.DispatchIssue{Key: heldBeneath, ResolvedRepo: "acme/widgets", Seq: 4, Type: "issue.updated",
			Status: "in_progress", Title: heldBeneath, Parent: finishedRoot, Rank: "C"}, engine)

		if got := issue(t, pool, heldBeneath); got.Parent == nil || *got.Parent != finishedRoot || !workflow.InWorkflow(got) {
			t.Fatalf("%s after the re-parent = %#v, want it in the workflow under %s: the fixture must move it, not end it", heldBeneath, got, finishedRoot)
		}
		assertRetroStarted(t, pool, inRetro, "after "+heldBeneath+" moved under "+finishedRoot)
	})

	t.Run("the last issue beneath it leaves while the tree is closed, and the root is reopened", func(t *testing.T) {
		pool, admission, engine := seedFinishingTree(t)
		planByOwner(t, pool, inRetro, record.TaskPlace{Kind: record.PlaceRetro})
		holdForChildren(t, pool, inRetro)
		closeFinishingTree(t, pool, admission, engine)
		apply(t, pool, admission, "beneath-done", intake.DispatchIssue{Key: heldBeneath, ResolvedRepo: "acme/widgets", Seq: 4, Type: "issue.updated",
			Status: "done", Title: heldBeneath, Parent: inRetro, Rank: "C"}, engine)
		assertHeldForChildren(t, pool, inRetro, "while its tree is closed")

		reopenFinishingTree(t, pool, admission, engine)

		if root := issue(t, pool, finishedRoot); root.Generation != 2 || root.Phase != phase.Admitted {
			t.Fatalf("the reopened root = %#v, want generation 2 at admitted: the promotion this case reads did not run", root)
		}
		assertRetroStarted(t, pool, inRetro, "once its tree runs again")
	})

}

// assertRetriesRefused applies to key, a parent held before its retro for its children, the
// operator's retry of the hold (`legion claims retry`, which names no architect) and the operator's
// restart of its implementer, and holds that each is refused 409 HELD_FOR_CHILDREN with want and
// leaves key held with no retro started.
func assertRetriesRefused(t *testing.T, pool *pgxpool.Pool, admission *Admission, engine intake.Handler, key, want string) {
	t.Helper()
	for i, fact := range []intake.Fact{
		intake.RetryOrEscalate{Issue: key, Decision: intake.RetryDecision, Reason: "try again"},
		intake.RestartPhase{Issue: key, Role: claim.RoleImplementer},
	} {
		result, err := applyRankedFact(t, context.Background(), pool, "api", fmt.Sprintf("retry-%s-%d", key, i), fact, engine, admission)
		if err != nil || result.Refusal == nil || result.Refusal.Status != 409 || result.Refusal.Code != "HELD_FOR_CHILDREN" || result.Refusal.Message != want {
			t.Fatalf("the release %T of %s = %+v, %v; want 409 HELD_FOR_CHILDREN %q", fact, key, result.Refusal, err, want)
		}
		assertHeldForChildren(t, pool, key, fmt.Sprintf("after the refused %T", fact))
	}
}

// A retry of a parent held before its retro for its children is refused, and where nothing
// beneath the parent is open, the retro waits only for the parent's tree to run (workflow's
// StartHeldRetro). If the tree is closed, the refusal names no child.
func TestARetryOfAParentHeldForItsChildrenSaysWhyItsRetroWaits(t *testing.T) {
	t.Parallel()
	t.Run("its tree is closed with nothing open beneath it", func(t *testing.T) {
		pool, admission, engine := seedFinishingTree(t)
		planByOwner(t, pool, inRetro, record.TaskPlace{Kind: record.PlaceRetro})
		holdForChildren(t, pool, inRetro)
		closeFinishingTree(t, pool, admission, engine)
		apply(t, pool, admission, "beneath-done", intake.DispatchIssue{Key: heldBeneath, ResolvedRepo: "acme/widgets", Seq: 4, Type: "issue.updated",
			Status: "done", Title: heldBeneath, Parent: inRetro, Rank: "C"}, engine)
		if root := issue(t, pool, finishedRoot); !root.TreeClosedAt(1) || workflow.InWorkflow(issue(t, pool, heldBeneath)) {
			t.Fatalf("the root = %#v and %s is in the workflow: %t; want the tree closed with nothing open beneath %s", root, heldBeneath,
				workflow.InWorkflow(issue(t, pool, heldBeneath)), inRetro)
		}
		assertHeldForChildren(t, pool, inRetro, "while its tree is closed")

		assertRetriesRefused(t, pool, admission, engine, inRetro, inRetro+" waits before its retro, and no issue holds it any longer: its tree "+finishedRoot+
			" waits in the line to be opened, and Legion starts its retro once the tree runs. This retry changed nothing.")
	})

}
