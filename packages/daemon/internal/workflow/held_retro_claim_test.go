package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A retro held before its start occupies no worker's claim. U (task a) has implementer and
// tester steps, and T (task b) has only an implementer step; both merge. A root resting on the
// parent's approval holds acceptance. U passes its tester while T runs on the implementer's
// claim, so U's retro waits. T then passes its last step and is held before its retro starts:
// U must start on the freed claim without ending the acceptance hold. Counting T's unstarted
// retro as a claim holder leaves both tasks waiting. The control holds a retro after it started:
// its process still works that act, so the other task must keep waiting for the claim.
func TestARetroHeldBeforeItsStartLeavesTheClaimToAWaitingRetro(t *testing.T) {
	t.Parallel()
	t.Run("an unstarted retro leaves the claim free", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		engine, _ := waitEngine()
		parent := stepRootOf(t, pool, basisAncestor, phase.Admitted)
		seedKeyed(t, pool, parent.Key, parent.Generation,
			keyedTask{id: "a", steps: []string{"implementer", "tester"}, state: record.TaskWaiting, merges: true},
			keyedTask{id: "b", steps: []string{"implementer"}, state: record.TaskWaiting, merges: true})
		firstStep(t, pool, engine, parent.Key)

		// A resting root holds acceptance without the independent awaiting_children transition
		// that an open Dispatch child can cause during admission.
		seedIssue(t, pool, record.Issue{Key: gatedRoot, Repo: parent.Repo, DefaultBranch: parent.DefaultBranch,
			GitHubRepo: parent.GitHubRepo, Tree: gatedRoot, Project: parent.Project, Title: "root resting on approval",
			Phase: phase.Admitted, Generation: 1, Status: "in_progress", Rank: "V", HandedOver: true,
			LastDispatchSeq: 1, ViewOf: basisAncestor})
		seedTreeLifecycle(t, pool, gatedRoot)
		waiting := pendingBasis()
		waiting.RegisteredAt = basisEngineNow
		seedGate(t, pool, record.PendOnBasis(record.DesignGate{Issue: gatedRoot, ArtifactID: gateDoc, LatestVersion: 4}, *waiting, "ask-100"))

		taskMoves(t, pool, engine, parent.Key, "a", TriggerImplementationReady, "")
		assertWaits(t, tasksOf(t, pool, engine, parent.Key), "b", stepPlace(1), record.StepWaitNone)
		taskMoves(t, pool, engine, parent.Key, "a", TriggerTesterPassed, "")
		assertWaits(t, tasksOf(t, pool, engine, parent.Key), "a", atRetro, record.StepWaitAgent)
		assertNothingStarted(t, pool, parent.Key, "a", atRetro)

		taskMoves(t, pool, engine, parent.Key, "b", TriggerImplementationReady, "")

		tasks := tasksOf(t, pool, engine, parent.Key)
		assertHeld(t, tasks, "b", atRetro, record.HoldForChildren)
		assertNothingStarted(t, pool, parent.Key, "b", atRetro)
		if gate := gatesOf(t, pool, gatedRoot)[record.DesignStepSpec]; !gate.PendingOnBasis() || gate.Basis.Pending.Ask != "ask-100" {
			t.Fatalf("the resting root's gate = %+v, want its acceptance hold still pending on ask-100", gate)
		}
		assertWaits(t, tasks, "a", atRetro, record.StepWaitNone)
		starts := startsIn(t, pool, parent.Key, claim.RoleImplementer, phase.Retro)
		if len(starts) != 1 || starts[0].PlanTask != "a" {
			t.Fatalf("the implementer's retro starts = %+v, want U's retro alone while T remains held before starting", starts)
		}
	})

	t.Run("a retro held after starting keeps its claim", func(t *testing.T) {
		t.Parallel()
		pool, engine, root, _ := namedTasks(t,
			keyedTask{id: "a", steps: []string{"implementer"}, state: record.TaskWaiting, merges: true},
			keyedTask{id: "b", steps: []string{"implementer"}, state: record.TaskWaiting, merges: true})
		taskMoves(t, pool, engine, root.Key, "a", TriggerImplementationReady, "")
		assertWaits(t, tasksOf(t, pool, engine, root.Key), "a", atRetro, record.StepWaitNone)
		if starts := startsIn(t, pool, root.Key, claim.RoleImplementer, phase.Retro); len(starts) != 1 || starts[0].PlanTask != "a" {
			t.Fatalf("the retro starts before the hold = %+v, want a's retro already started", starts)
		}

		mustTake(t, "the failure of a's already-started retro", applyFacts(t, pool, engine)("retro-failed", failedClaimOf(root.Key, claim.RoleImplementer, "a")))

		tasks := tasksOf(t, pool, engine, root.Key)
		assertHeld(t, tasks, "a", atRetro, "")
		assertWaits(t, tasks, "b", stepPlace(1), record.StepWaitAgent)
		assertNothingStarted(t, pool, root.Key, "b", stepPlace(1))
		if starts := roleStartsOf(t, pool, root.Key, claim.RoleImplementer); len(starts) != 2 {
			t.Fatalf("the implementer starts after the hold = %+v, want a's implementation and retro only", starts)
		}
	})
}
