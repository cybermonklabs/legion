package workflowcore_test

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// A move into the owner's step, which owes no worker task, still enters it through the engine's
// own move: the issue stands at accepting with its status, and the step's start opens its run there,
// as every move into accepting starts the accepting step.
func TestAMoveIntoTheOwnersStepEntersItThroughTheEnginesMove(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Reviewing, nil)
	r.carry("accept", func(s *workflow.State) { s.Tasks[0].At = 5 })
	if n := r.count(`select count(*) from issues where key = $1 and phase = 'accepting'`, issueKey); n != 1 {
		t.Errorf("issues standing at accepting = %d, want 1", n)
	}
	if n := r.count(`select count(*) from step_starts where issue = $1 and kind = 'step' and place = 5`, issueKey); n != 1 {
		t.Errorf("runs of the accepting step = %d, want the one its start opens", n)
	}
}
