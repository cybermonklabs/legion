package workflow

import (
	"regexp"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// stepWordOfEveryDispatch is a step word that Dispatch's plan record takes in every release: the
// check of the release before the one that joins steps (workflowstore's attributes in
// packages/envoy), which cuts the word at `:` and holds the role to a step record's role
// (roleForm) and the key to stepKeyForm, so it refuses a word with `+` with 400 PLAN_INPUT, which
// ends the outbox row (internal/daemon's recordRefused).
var stepWordOfEveryDispatch = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}(:[a-z][a-z0-9-]*)?$`)

// The plan node of a run whose steps join the tester and the reviewer, the default steps of this
// release, names each step by its own word (plan.Words), one word for each place, and no word with
// `+`: a Dispatch of the release before takes it, so the daemon can deploy before Dispatch, and a
// Dispatch of this release takes it too. The join stays in the store (record.PlanStep.Together),
// and the words with `+` are plan.Written's, which this node does not write. The fault it catches
// is a node that writes the joined word, which a Dispatch of the release before refuses for good,
// so that run's plan never reaches it (its control: planNode with plan.Written for plan.Words).
func TestThePlanNodeNamesEachStepOfAJoinByItsOwnWord(t *testing.T) {
	t.Parallel()
	issue := record.Issue{Key: "LEGION-208", Generation: 1}
	steps := planSteps(record.BuiltinDeployment, issue.Key, issue.Generation, defaultTask, config.Project{}.RunsByDefault())
	if joined := slices.IndexFunc(steps, func(step record.PlanStep) bool { return step.Together }); joined < 0 {
		t.Fatalf("the default steps' rows %+v hold no step run together with the step before it: the fixture holds no join", steps)
	}
	if got, want := plan.Written(record.NamedSteps(steps)), []string{"planner", "implementer", "tester+reviewer", "acceptance:owner"}; !slices.Equal(got, want) {
		t.Fatalf("the default steps' rows are written %q, want %q", got, want)
	}
	node := planNode(issue, Walk{Task: defaultTask, Steps: steps, Stored: true, Merges: true})
	want := []string{"planner", "implementer", "tester", "reviewer", "acceptance:owner"}
	if len(node.Tasks) != 1 || !slices.Equal(node.Tasks[0].Steps, want) {
		t.Fatalf("the plan node of a run on joined steps = %+v, want the one task with the steps %q, each its own word", node, want)
	}
	for _, word := range node.Tasks[0].Steps {
		if !stepWordOfEveryDispatch.MatchString(word) {
			t.Errorf("the plan node names the step %q, which a Dispatch of the release before refuses", word)
		}
	}
}
