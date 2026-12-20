package workflow

import (
	"testing"

	coreworkflow "github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func verifyingOtherDoorsRig(t *testing.T) *waitRig {
	t.Helper()
	rig, _ := twoTestingTasks(t)
	rig.mergeRoot()
	rig.stands(waitRoot, phase.Verifying, "testing")
	state := committedCoreState(t, rig.pool, rig.engine, waitRoot)
	var done, verifying bool
	for _, task := range state.Tasks {
		if task.ID == "b" && task.State == coreworkflow.TaskDone {
			done = true
		}
		if task.ID == "a" && task.State == coreworkflow.TaskVerifying {
			verifying = true
		}
	}
	if !done || !verifying {
		t.Fatalf("core loaded tasks %+v; want b done and a verifying", state.Tasks)
	}
	return rig
}

func TestVerifyingOtherDoorsOwnerStopOfDoneTask(t *testing.T) {
	t.Parallel()
	t.Run("done while another task verifies", func(t *testing.T) {
		rig := verifyingOtherDoorsRig(t)
		root := rig.issue(waitRoot)
		result := rig.apply("stop-done-b", ownersStop(t, root, "b"))
		if result.Refusal == nil || result.Refusal.Code != "TASK_DONE" {
			t.Fatalf("stop of done b = %+v, want TASK_DONE", result)
		}
		assertTask(t, tasksOf(t, rig.pool, rig.engine, root.Key), "b", record.TaskDone, stepPlace(2))
		rig.stands(waitRoot, phase.Verifying, "testing")
	})
	t.Run("running task outside verifying stops and restarts", func(t *testing.T) {
		pool := migratedPool(t)
		engine := returnEngine()
		root := stoppedAtTesting(t, pool, engine)
		assertTask(t, tasksOf(t, pool, engine, root.Key), "a", record.TaskStopped, stepPlace(2))
		mustTake(t, "todo on stopped root", applyFacts(t, pool, engine)("restart-stopped", personsTodo(root.Key)))
		assertTask(t, tasksOf(t, pool, engine, root.Key), "a", record.TaskRunning, stepPlace(1))
	})
}

func TestVerifyingOtherDoorsPlanVersionOfDoneTask(t *testing.T) {
	t.Parallel()
	t.Run("changed done task while another task verifies", func(t *testing.T) {
		rig := verifyingOtherDoorsRig(t)
		root := rig.issue(waitRoot)
		result := rig.apply("change-done-b", laterVersion(t, root.Key, root.Generation, 2,
			keyed(t, "a", "", []string{"implementer", "tester"}, "b"),
			keyed(t, "b", " Changed.", []string{"implementer", "tester"})))
		if result.Refusal == nil || result.Refusal.Code != "TASK_DONE" {
			t.Fatalf("version changing done b = %+v, want TASK_DONE", result)
		}
		assertTask(t, tasksOf(t, rig.pool, rig.engine, root.Key), "b", record.TaskDone, stepPlace(2))
		rig.stands(waitRoot, phase.Verifying, "testing")
	})
	t.Run("changed stopped task outside verifying restarts", func(t *testing.T) {
		pool := migratedPool(t)
		engine := returnEngine()
		root := stoppedAtTesting(t, pool, engine)
		result := applyFacts(t, pool, engine)("change-stopped", laterVersion(t, root.Key, root.Generation, 3,
			givenTask(t, "Build the widget again.", "implementer", "tester")))
		mustTake(t, "version changing stopped a", result)
		assertTask(t, tasksOf(t, pool, engine, root.Key), "a", record.TaskRunning, stepPlace(1))
	})
}
