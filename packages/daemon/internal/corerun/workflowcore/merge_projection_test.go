package workflowcore_test

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/core/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
)

func TestLoadedMergingStepsNeverImplement(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Planning)
	state := r.load(workflow.Event{})
	merges, implementations := 0, 0
	for _, task := range state.Tasks {
		for _, step := range task.Line {
			if step.Phase == workflow.Merging {
				merges++
				if step.Implements {
					t.Errorf("task %s has a merging step marked Implements", task.ID)
				}
			} else if step.Implements {
				implementations++
			}
		}
	}
	if merges == 0 || implementations == 0 {
		t.Fatalf("fixture loaded %d merging and %d implementation steps; want both", merges, implementations)
	}
}
