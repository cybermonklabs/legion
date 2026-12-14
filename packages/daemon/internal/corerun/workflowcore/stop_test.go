package workflowcore_test

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// The core's stop of a task goes through the engine's own stop: the task stops where it stands, the
// issue is held for the stop from that phase, and the hold is dated when it began, as every stop
// the engine makes dates it.
func TestACoreStopIsTheEnginesStop(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Testing, nil)
	r.carry("stop", func(s *workflow.State) {
		s.Tasks[0].State, s.Tasks[0].StoppedReason = workflow.TaskStopped, "stopped by its owner"
	})
	if n := r.count(`select count(*) from plan_tasks where issue = $1 and state = 'stopped' and stopped_reason = 'stopped by its owner'`, issueKey); n != 1 {
		t.Errorf("tasks stopped for the owner's reason = %d, want 1", n)
	}
	if n := r.count(`select count(*) from issues where key = $1 and phase = 'held'`, issueKey); n != 1 {
		t.Errorf("issues held = %d, want 1", n)
	}
	if n := r.count(`select count(*) from issue_holds where issue = $1`, issueKey); n != 1 {
		t.Errorf("dated holds = %d, want the stop's one", n)
	}
}
