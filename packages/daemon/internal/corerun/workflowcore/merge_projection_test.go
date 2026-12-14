package workflowcore_test

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// A merge is not an implementation step, even on a plan that includes both.
// Marking PlaceMerge as implementing would make the core apply the wrong rule.
func TestLoadedMergingStepsNeverImplement(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Planning, nil)
	state := r.load(workflow.NewRestart(0))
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
