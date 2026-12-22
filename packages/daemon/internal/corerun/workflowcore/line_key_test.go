package workflowcore

import (
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The core copies the plan key into workflow.LineStep.Key so a move-back refusal can list the
// steps as role:key (plan.Words). For `implementer checker:k linter acceptance:owner`, the keys
// are "", "k", "", and "owner". The retro and merge are not plan steps and have no key.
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
	read, err := l.lineSteps("legion", "LEGION-208", true)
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
