package workflow

import (
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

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
