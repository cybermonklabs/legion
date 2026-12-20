package workflow

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The work under a parent holds none of the parent's own starts: an issue beneath it in the
// workflow, a root resting on its approval and an open Dispatch child each leave the next move of
// the parent's task as it is with none of them. Only the parent's close waits for its children,
// and its refusal says so with the code rerun_child answers for a running child.

// reviewingOverAChild is LEGION-208 walking `implementer reviewer` on today's line, at its review,
// step 2, with heldParentChild in implementing beneath it.
func reviewingOverAChild(t *testing.T) (*pgxpool.Pool, *Engine) {
	t.Helper()
	pool := migratedPool(t)
	engine, _ := loggedEngine()
	root := stepRoot(t, pool, phase.Admitted)
	seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "reviewer")
	stepChild(t, pool, heldParentChild, phase.Implementing, nil)
	move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	walksTodaysLine(t, pool, root.Key, root.Generation)
	move(t, pool, engine, root.Key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
	assertWalksAt(t, pool, engine, root.Key, phase.Reviewing, record.TaskPlace{Kind: record.PlaceStep, Position: 2})
	return pool, engine
}

// retroStarted fails unless key stands in its retro, task a running at the retro's place, with
// one start of the implementer's retro and no retro-held notice; why is the step read after.
func retroStarted(t *testing.T, pool *pgxpool.Pool, engine *Engine, key, why string) {
	t.Helper()
	assertWalksAt(t, pool, engine, key, phase.Retro, record.TaskPlace{Kind: record.PlaceRetro})
	if starts := startsIn(t, pool, key, claim.RoleImplementer, phase.Retro); len(starts) != 1 {
		t.Fatalf("%s %s has the retro's starts %+v, want one", key, why, starts)
	}
	if notices := noticesOf(t, pool, key, "retro-held"); len(notices) != 0 {
		t.Fatalf("%s %s was told %+v, want no retro-held notice", key, why, notices)
	}
}

// The pass of a parent's last step, its review on a plan with no acceptance step, starts its
// retro while an issue beneath it is still in the workflow.
func TestTheLastStepsPassOverAnIssueBeneathStartsTheRetro(t *testing.T) {
	t.Parallel()
	pool, engine := reviewingOverAChild(t)

	approveReview(t, pool, engine)

	retroStarted(t, pool, engine, "LEGION-208", "after the reviewer's pass")
}

// The pass of a parent's last step starts its retro while a root of another tree rests its
// design-gate step on the parent's open approval request.
func TestTheLastStepsPassUnderARestingRootStartsTheRetro(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := gatedStepEngine(config.DesignGateRootIssues, nil)
	seedIssue(t, pool, record.Issue{Key: basisAncestor, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: basisAncestor, Project: "LEGION", Title: "ancestor", Phase: phase.Admitted, Generation: 1, Status: "in_progress", Rank: "T", LastDispatchSeq: 1})
	seedTreeLifecycle(t, pool, basisAncestor)
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: basisAncestor, Repo: "sjawhar/legion", Number: 41,
		Branch: "legion/" + basisAncestor, HeadSHA: "head", Failing: []string{}})
	reviewingWithoutAcceptance(t, pool, engine, basisAncestor)
	seedIssue(t, pool, record.Issue{Key: gatedRoot, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: gatedRoot, Project: "LEGION", Title: "root", Phase: phase.Admitted, Generation: 1, Status: "in_progress", Rank: "U",
		HandedOver: true, LastDispatchSeq: 1, ViewOf: basisAncestor})
	seedSlot(t, pool, record.Slot{Issue: gatedRoot, Index: 0, AdmittedAt: basisEngineNow})
	seedArchitectClaim(t, pool, gatedRoot)
	waiting := pendingBasis()
	waiting.RegisteredAt = basisEngineNow
	seedGate(t, pool, record.PendOnBasis(record.DesignGate{Issue: gatedRoot, ArtifactID: gateDoc, LatestVersion: 4}, *waiting, "ask-100"))

	approvesReviewOf(t, pool, engine, basisAncestor)

	retroStarted(t, pool, engine, basisAncestor, "after the reviewer's pass")
}

// A move of a parent's task between two steps starts the next step's worker while a Dispatch
// child of the parent is open: the tester's pass starts the reviewer.
func TestAPhaseStartUnderAnOpenChildIsMade(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := testEngine(config.DesignGateRootIssues, nil)
	cwSeedParent(t, pool, cwParent, phase.Testing, 42)
	seedMirrorChild(t, pool, cwChild, "todo", cwParent)
	handoff := record.PhaseRow{Issue: cwParent, Role: claim.RoleTester, Summary: "the work of testing", Verdict: "pass"}

	cwTransition(t, pool, engine, cwParent, TriggerTesterPassed, phase.Reviewing, handoff, "the words of the move")

	if got := storedIssue(t, pool, cwParent); got.Phase != phase.Reviewing {
		t.Fatalf("%s after the tester's pass stands in %s, want reviewing", cwParent, got.Phase)
	}
	if starts := roleStartsOf(t, pool, cwParent, claim.RoleReviewer); len(starts) != 1 {
		t.Fatalf("the reviewer's starts after the tester's pass = %+v, want one", starts)
	}
	if kinds := noticeKinds(t, pool, cwParent); slices.Contains(kinds, record.NoticeKind("awaiting-children")) {
		t.Fatalf("the notices after the tester's pass = %v, want no awaiting-children notice", kinds)
	}
}

// A task whose needs are done once the run is under way starts its first step's worker, an agent
// no other step holds, while a Dispatch child of the issue is open.
func TestAReadyTaskUnderAnOpenChildStartsItsFirstStep(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Admitted)
	seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "tester")
	seedMirrorChild(t, pool, cwChild, "todo", root.Key)

	onTask(t, pool, engine, root.Key, "a", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
		return engine.startReady(ctx, tx, s.issue, s.plan, "", "the owner gave version 3 of the plan")
	})

	if got := storedIssue(t, pool, root.Key); got.Phase != phase.Implementing {
		t.Fatalf("%s after the ready start stands in %s, want implementing", root.Key, got.Phase)
	}
	if starts := roleStartsOf(t, pool, root.Key, claim.RoleImplementer); len(starts) != 1 {
		t.Fatalf("the implementer's starts after the ready start = %+v, want one", starts)
	}
}

// A parent's retro, started by its last step's pass while an issue beneath it is in the
// workflow, stands started once that issue leaves, though the parent's tree runs nothing then.
func TestARetroStartedOverAnIssueBeneathNeedsNoRunningTree(t *testing.T) {
	t.Parallel()
	pool, engine := reviewingOverAChild(t)
	if _, err := pool.Exec(t.Context(), `delete from tree_lifecycles where tree = $1`, "LEGION-208"); err != nil {
		t.Fatalf("take LEGION-208's tree out of running: %v", err)
	}

	approveReview(t, pool, engine)
	childLeavesDone(t, pool, engine)

	retroStarted(t, pool, engine, "LEGION-208", "after the reviewer's pass and the child's leave")
}

// The close of a root at admitted waits for its children (R41): an issue beneath it in the
// workflow and an open Dispatch child each refuse it with CHILD_RUNNING. A root of another tree
// resting on the root's approval holds nothing of its close.
func TestTheCloseOfARootOverItsChildrenIsRefusedChildRunning(t *testing.T) {
	t.Parallel()
	admittedRoot := func(t *testing.T, pool *pgxpool.Pool) {
		t.Helper()
		seedIssue(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
			Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Admitted, Generation: 1, Status: "in_progress", Rank: "U"})
	}
	t.Run("an issue beneath in the workflow", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		admittedRoot(t, pool)
		seedBeneath(t, pool, "LEGION-209", "LEGION-208", "LEGION-208", phase.Planning, "in_progress")
		refusedWith(t, closeRootNow(t, pool, "close-beneath", "LEGION-208"), "CHILD_RUNNING", "LEGION-209")
	})
	t.Run("an open Dispatch child", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		admittedRoot(t, pool)
		seedMirrorChild(t, pool, "LEGION-209", "backlog", "LEGION-208")
		refusedWith(t, closeRootNow(t, pool, "close-open-child", "LEGION-208"), "CHILD_RUNNING", "LEGION-209 (backlog)")
	})
	t.Run("a root resting on the root's approval", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		engine := testEngine(config.DesignGateRootIssues, nil)
		seedIssue(t, pool, record.Issue{Key: basisAncestor, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
			Tree: basisAncestor, Project: "LEGION", Title: "ancestor", Phase: phase.Admitted, Generation: 1, Status: "in_progress", Rank: "T",
			HandedOver: true, LastDispatchSeq: 1})
		seedTreeLifecycle(t, pool, basisAncestor)
		registerResting(t, pool, applyFacts(t, pool, engine))
		if result := closeRootNow(t, pool, "close-resting", basisAncestor); result.Refusal != nil {
			t.Fatalf("the close of %s with a root resting on its approval = %+v, want it taken", basisAncestor, result.Refusal)
		}
		if got := phaseOf(t, pool, basisAncestor); got != phase.Done {
			t.Fatalf("%s after the close stands in %s, want done", basisAncestor, got)
		}
	})
}
