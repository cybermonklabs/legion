package workflow

import (
	"reflect"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

// A parent whose plan of one task has no acceptance step is held before its retro for the issues
// beneath it on its task too (arrive's holdTask): of LEGION-208's one task a, `implementer
// reviewer`, a's approved review passes its last step while LEGION-209 is open beneath it, so a is
// held at its retro for the issues beneath, and the issue is held from retro for them. The child's
// done, whose settle releases the parent, takes a out of its hold to run at its retro (StartHeldRetro
// and its scope's release), writes the issue in retro and starts a's implementer there once.
// The task row and the issue say the same: the task is held while the issue is held for it, and
// runs again once the issue leaves its hold.
//
// The fault it catches is a hold written on the issue alone for a plan of one task (its control:
// arrive holding the task only where the plan holds several), and a release that leaves the task
// held (its control: StartHeldRetro without its scope's release, whose write of the issue in retro
// over a held task the derivation refuses).
func TestAOneTaskParentHeldForItsChildrenHoldsItsTask(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Reviewing)
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"implementer", "reviewer"}, state: record.TaskRunning, place: stepPlace(2)})
	stepChild(t, pool, heldParentChild, phase.Implementing, nil)
	retro := record.TaskPlace{Kind: record.PlaceRetro}
	taskMoves(t, pool, engine, root.Key, "a", TriggerReviewApproved, "")
	task := tasksOf(t, pool, engine, root.Key)["a"]
	if task.State != record.TaskHeld || task.Place != retro || task.HoldReason != record.HoldForChildren {
		t.Fatalf("task a of %s after its approval = %s at %+v (hold %q), want held at its retro for its children", root.Key, task.State, task.Place, task.HoldReason)
	}
	if held := issueOf(t, pool, engine, root.Key); held.Phase != phase.Held ||
		!reflect.DeepEqual(held.Hold, &record.Hold{From: phase.Retro, Reason: record.HoldForChildren, Since: new(engine.now())}) {
		t.Fatalf("%s after a's approval stands in %s with hold %+v, want held from retro for its children since the engine's %s", root.Key, held.Phase, held.Hold, engine.now())
	}

	childLeavesDone(t, pool, engine)

	assertTask(t, tasksOf(t, pool, engine, root.Key), "a", record.TaskRunning, retro)
	if issue := issueOf(t, pool, engine, root.Key); issue.Phase != phase.Retro || issue.Hold != nil {
		t.Fatalf("%s after its child's leave stands in %s with hold %+v, want retro with no hold", root.Key, issue.Phase, issue.Hold)
	}
	if starts := startsIn(t, pool, root.Key, claim.RoleImplementer, phase.Retro); len(starts) != 1 {
		t.Fatalf("the starts of the implementer of %s in retro = %+v, want the one start of a's retro", root.Key, starts)
	}
}
