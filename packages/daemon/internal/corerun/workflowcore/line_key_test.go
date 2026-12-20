package workflowcore

import (
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The core's line step carries the plan's key of its step (workflow.LineStep.Key, "" for a step
// with no key), which the move back's words write in the list of a task's steps as its plan writes
// them, `role:key` (plan.Words; LEGION's decision of 2026-12-18 03:20Z, INFRA-3570 S6): a stored
// plan `implementer checker:k linter acceptance:owner` answers the keys "", "k", "", "owner", and
// the retro and the merge, which no plan step works, answer none.
func TestTheLineStepCarriesThePlanKeyOfItsStep(t *testing.T) {
	t.Parallel()
	words := []struct {
		role string
		key  string
		kind plan.Type
	}{{"implementer", "", plan.TypeImplementation}, {"checker", "k", ""}, {"linter", "", ""}, {"acceptance", "owner", "acceptance"}}
	var steps []record.PlanStep
	for i, w := range words {
		steps = append(steps, record.PlanStep{Issue: "LEGION-208", Generation: 1, Task: "a", Position: i + 1, Role: w.role, Type: w.kind, AgentKey: w.key})
	}
	l := line{task: record.PlanTask{Task: "a", Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}}, planned: true, steps: steps,
		phases: record.Line(steps, true)}
	read, err := l.lineSteps("legion", "LEGION-208")
	if err != nil {
		t.Fatalf("read the line of task a: %v", err)
	}
	var keys []string
	for _, step := range read {
		keys = append(keys, step.Key)
	}
	if want := []string{"", "k", "", "owner", "", ""}; !slices.Equal(keys, want) {
		t.Fatalf("the keys of the line of `implementer checker:k linter acceptance:owner` with its retro and merge = %q, want %q", keys, want)
	}
}
