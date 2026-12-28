package workflowcore

import (
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/plan"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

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
