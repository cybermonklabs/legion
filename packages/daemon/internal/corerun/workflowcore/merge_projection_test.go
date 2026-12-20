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

// INFRA-6532, the Lean copy's Rows.ImplementsAtSteps (Rows/Inputs.lean), which the progress proof
// reads: a step of a loaded line that implements stands at no acceptance, retro or merge.
// The adapter marks Implements only at a step place whose plan step is of the type implementation
// (lineSteps, line.go:174): the retro, whose agent is the task's last implementation step's
// (record.StepOfPlace), is no step place, and the owner's acceptance is a step of the type review.
// The converse holds on the same line: the implementer's step, at implementing, implements.
// TestLoadedMergingStepsNeverImplement holds the merge alone.
func TestALoadedStepImplementsOnlyAtAStepPlace(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Planning, nil)
	state := r.load(workflow.Event{})
	phases := map[workflow.Phase]bool{}
	implementations := 0
	for _, task := range state.Tasks {
		for i, step := range task.Line {
			phases[step.Phase] = true
			if step.Phase == workflow.Implementing && !step.Implements {
				t.Errorf("task %s's place %d, the implementer's step, does not implement; want a step of the type implementation to", task.ID, i+1)
			}
			if !step.Implements {
				continue
			}
			implementations++
			switch step.Phase {
			case workflow.Accepting, workflow.Retro, workflow.Merging:
				t.Errorf("task %s's place %d, at %s, implements; want only a step place of the type implementation to", task.ID, i+1, step.Phase)
			}
		}
	}
	if implementations == 0 || !phases[workflow.Accepting] || !phases[workflow.Retro] || !phases[workflow.Merging] {
		t.Fatalf("UNKNOWN: the fixture loaded %d implementing steps over the phases %v; want one beside an acceptance, a retro and a merge",
			implementations, phases)
	}
}
