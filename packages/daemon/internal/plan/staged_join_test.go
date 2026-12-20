package plan

import (
	"slices"
	"strings"
	"testing"
)

func TestAJoinIsAccepted(t *testing.T) {
	for _, joined := range []string{"tester+reviewer", "reviewer+tester"} {
		t.Run(joined, func(t *testing.T) {
			if got := Refusals(oneTask("change", "implementer "+joined+" acceptance:owner"), builtin); len(got) != 0 {
				t.Fatalf("joined plan refused: %+v", got)
			}
			if got := Refusals(oneTask("change", "implementer "+strings.ReplaceAll(joined, "+", " ")+" acceptance:owner"), builtin); len(got) != 0 {
				t.Fatalf("otherwise identical serial plan refused: %+v", got)
			}
		})
	}
	t.Run("owner acceptance", func(t *testing.T) {
		if got := Refusals(oneTask("change", "implementer tester+acceptance:owner"), builtin); len(got) != 0 {
			t.Fatalf("a join holding the owner's acceptance was refused: %+v", got)
		}
	})
	t.Run("the implementer", func(t *testing.T) {
		want := []Refusal{{Task: "change", Reason: "task change runs the steps planner+implementer together, at steps 1 to 2, and step 2 names implementer, a step of the type implementation: the steps of a join read one head, which a step of that type makes, so it runs alone."}}
		if got := Refusals(oneTask("change", "planner+implementer tester acceptance:owner"), builtin); !slices.Equal(got, want) {
			t.Fatalf("a join holding the implementer = %+v, want %+v", got, want)
		}
	})
}

// A join may contain a plan role or steps sharing a key, but it does not remove model checks.
func TestAJoinBesideARoleOfThePlanKeepsModelChecks(t *testing.T) {
	deployment := Deployment{Roles: BuiltinRoles(), Models: []string{"m-one", "m-two"}, ModelsShown: []string{"m-one", "m-two"}}
	critic := func(model string) PlanRole { return PlanRole{Name: "critic", Type: TypeReview, Model: model} }
	for _, tc := range []struct {
		name, steps string
		critic      PlanRole
		want        []Refusal
	}{
		{name: "a join of a role of the plan", steps: "implementer tester+critic acceptance:owner", critic: critic("")},
		{name: "one key on two steps of a join beside a role of the plan", steps: "implementer tester:a+reviewer:a critic acceptance:owner", critic: critic("")},
		{name: "a key on a role of the plan of another model beside a join", steps: "implementer:a tester+reviewer critic:a acceptance:owner", critic: critic("m-two"), want: []Refusal{
			{Task: "change", Reason: "the key a names one agent for implementer at step 1 of task change and critic at step 4 of task change, whose roles run on two models (the default model, m-two); one agent runs on one model."},
		}},
		{name: "the owner on a role of the plan of another model beside a join", steps: "implementer tester+reviewer critic:owner", critic: critic("m-two"), want: []Refusal{
			{Task: "change", Reason: "step 4 of task change names the key owner." + notYet},
			{Task: "change", Reason: "step 4 of task change names critic:owner, whose model m-two is not the owner's (the default model); the owner runs on its own model."},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := oneTask("change", tc.steps)
			p.Roles = []PlanRole{tc.critic}
			got := Refusals(p, deployment)
			if !slices.Equal(got, tc.want) {
				t.Errorf("refusals of %q = %+v, want %+v", tc.steps, got, tc.want)
			}
		})
	}
}
