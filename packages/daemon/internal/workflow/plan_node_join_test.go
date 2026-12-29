package workflow

import (
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/plan"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func TestThePlanNodeNamesEachStepOfAJoinByItsOwnWord(t *testing.T) {
	t.Parallel()
	issue := record.Issue{Key: "LEGION-208", Generation: 1}
	steps := []record.PlanStep{
		{Role: "planner", Type: plan.TypePlanning, Agent: "planner"},
		{Role: "implementer", Type: plan.TypeImplementation, Agent: "implementer"},
		{Role: "tester", Type: plan.TypeTesting, Agent: "tester"},
		{Role: "reviewer", Type: plan.TypeReview, Agent: "reviewer", Together: true},
		{Role: "acceptance", Type: plan.TypeReview, AgentKey: "owner"},
	}
	for i := range steps {
		steps[i].Issue, steps[i].Generation, steps[i].Task, steps[i].Position = issue.Key, issue.Generation, defaultTask, i+1
	}
	if joined := slices.IndexFunc(steps, func(step record.PlanStep) bool { return step.Together }); joined < 0 {
		t.Fatalf("the default steps' rows %+v hold no step run together with the step before it: the fixture holds no join", steps)
	}
	if got, want := plan.Written(record.NamedSteps(steps)), []string{"planner", "implementer", "tester+reviewer", "acceptance:owner"}; !slices.Equal(got, want) {
		t.Fatalf("the default steps' rows are written %q, want %q", got, want)
	}
	node := planNode(issue, []Walk{{Task: defaultTask, Steps: steps, Stored: true, Merges: true}}, nil)
	want := []string{"planner", "implementer", "tester", "reviewer", "acceptance:owner"}
	if len(node.Tasks) != 1 || !slices.Equal(node.Tasks[0].Steps, want) {
		t.Fatalf("the plan node of a run on joined steps = %+v, want the one task with the steps %q, each its own word", node, want)
	}
}
