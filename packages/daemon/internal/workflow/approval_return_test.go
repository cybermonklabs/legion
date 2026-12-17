package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// An ended approval whose work changed moves the task to a step chosen by its type, not by a role's
// name: the step that attests the work (testing, else review), and for a request for changes the
// implementation step first. A task with no such step has none to return to.
func TestAnEndedApprovalReturnsToAStepOfItsType(t *testing.T) {
	t.Parallel()
	steps := func(types ...plan.Type) Walk {
		var w Walk
		for _, typ := range types {
			w.Steps = append(w.Steps, record.PlanStep{Type: typ})
		}
		return w
	}
	for _, tc := range []struct {
		name    string
		walk    Walk
		changes bool
		want    int
	}{
		{name: "a testing step", walk: steps(plan.TypeImplementation, plan.TypeTesting, plan.TypeReview), want: 2},
		{name: "a review step alone", walk: steps(plan.TypeImplementation, plan.TypeReview), want: 2},
		{name: "a request for changes", walk: steps(plan.TypeImplementation, plan.TypeTesting, plan.TypeReview), changes: true, want: 1},
		{name: "no step that attests", walk: steps(plan.TypeImplementation)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			place, found := approvalReturn(tc.walk, tc.changes)
			if tc.want == 0 {
				if found {
					t.Fatalf("return place = %+v, want none", place)
				}
				return
			}
			if !found || place != (record.TaskPlace{Kind: record.PlaceStep, Position: tc.want}) {
				t.Fatalf("return place = %+v (%t), want step %d", place, found, tc.want)
			}
		})
	}
}
