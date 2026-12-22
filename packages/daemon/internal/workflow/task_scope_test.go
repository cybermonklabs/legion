package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A terminal child wait parks the retro start, not the default task. Reconcile with the
// child open and again after it leaves to catch both an early start and a dropped start.
func TestAOneTaskParentHeldForItsChildrenHoldsItsTask(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Reviewing)
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"implementer", "reviewer"}, state: record.TaskRunning, place: stepPlace(2)})
	useDefaultPlanSource(t, pool, root.Key, root.Generation)
	stepChild(t, pool, heldParentChild, phase.Implementing, nil)
	retro := record.TaskPlace{Kind: record.PlaceRetro}
	taskMoves(t, pool, engine, root.Key, "a", TriggerReviewApproved, "")
	wait := assertTerminalChildrenWait(t, pool, engine, root.Key, phase.Retro, retro, heldParentChild)
	if !wait.Since.Equal(engine.now()) {
		t.Fatalf("the retro wait began at %s, want %s", wait.Since, engine.now())
	}
	if starts := startsIn(t, pool, root.Key, claim.RoleImplementer, phase.Retro); len(starts) != 0 {
		t.Fatalf("the reviewer approval queued retro starts %+v while the child was open, want none", starts)
	}
	if reconcileTerminalChildrenWait(t, pool, engine, root.Key) {
		t.Fatal("reconciliation released the retro while its child was open")
	}

	childLeavesDone(t, pool, engine)
	if !reconcileTerminalChildrenWait(t, pool, engine, root.Key) {
		t.Fatal("reconciliation did not release the retro after its child left")
	}

	assertTask(t, tasksOf(t, pool, engine, root.Key), "a", record.TaskRunning, retro)
	if issue := issueOf(t, pool, engine, root.Key); issue.Phase != phase.Retro || issue.Hold != nil || issue.ChildrenWait != nil {
		t.Fatalf("%s after release stands in %s with hold %+v and wait %+v, want retro with neither", root.Key, issue.Phase, issue.Hold, issue.ChildrenWait)
	}
	if starts := startsIn(t, pool, root.Key, claim.RoleImplementer, phase.Retro); len(starts) != 1 {
		t.Fatalf("the starts of the implementer of %s in retro = %+v, want the one start of a's retro", root.Key, starts)
	}
}
