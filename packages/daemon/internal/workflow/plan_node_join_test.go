package workflow

import (
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The plan node of a run whose stored steps join the tester and the reviewer names each step by
// its own word (plan.Words), one word for each place, and no word with `+`: a Dispatch of the
// release before takes it, so the daemon can deploy before Dispatch, and a
// Dispatch of this release takes it too. The join stays in the store (record.PlanStep.Together),
// and the words with `+` are plan.Written's, which this node does not write. The fault it catches
// is a node that writes the joined word, which a Dispatch of the release before refuses for good,
// so that run's plan never reaches it (its control: planNode with plan.Written for plan.Words).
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
