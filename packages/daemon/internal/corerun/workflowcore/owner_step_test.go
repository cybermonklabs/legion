package workflowcore_test

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/core/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
)

func TestAMoveIntoTheOwnersStepEntersItThroughTheEnginesMove(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Reviewing)
	r.carry("accept", func(s *workflow.State) { s.Tasks[0].At = 5 })
	if n := r.count(`select count(*) from issues where key = $1 and phase = 'accepting'`, issueKey); n != 1 {
		t.Errorf("issues standing at accepting = %d, want 1", n)
	}
	if n := r.count(`select count(*) from retained_runs where issue = $1 and kind = 'step' and place = 5`, issueKey); n != 1 {
		t.Errorf("runs of the accepting step = %d, want the one its start opens", n)
	}
}
