package plan

import (
	"slices"
	"strings"
	"testing"
)

func TestConfiguredDefaultJoinsAreRefused(t *testing.T) {
	for _, joined := range []string{"tester+reviewer", "reviewer+tester"} {
		t.Run(joined, func(t *testing.T) {
			refusals := defaultRefusals(t, "implementer "+joined+" acceptance:owner")
			want := []Refusal{{Task: DefaultTask, Reason: "task default runs the steps " + joined + " together, at steps 2 to 3." + notYet}}
			if !slices.Equal(refusals, want) {
				t.Fatalf("joined default refusals = %+v, want %+v", refusals, want)
			}
			if got := defaultRefusals(t, "implementer "+strings.ReplaceAll(joined, "+", " ")+" acceptance:owner"); len(got) != 0 {
				t.Fatalf("otherwise identical serial default refused: %+v", got)
			}
		})
	}
}

func TestConfiguredDefaultJoinsNameWrongRolesAndSharedKeys(t *testing.T) {
	for _, tc := range []struct {
		steps string
		want  []Refusal
	}{
		{"implementer tester+planner acceptance:owner", []Refusal{
			{Task: DefaultTask, Reason: "task default runs the steps tester+planner together, at steps 2 to 3." + notYet},
			{Task: DefaultTask, Reason: "task default runs the steps tester+planner together, at steps 2 to 3, and this release runs together the steps of the tester and the reviewer alone." + notYet},
		}},
		{"implementer tester:a+reviewer:a acceptance:owner", []Refusal{
			{Task: DefaultTask, Reason: "task default runs the steps tester:a+reviewer:a together, at steps 2 to 3." + notYet},
			{Task: DefaultTask, Reason: "task default runs the steps tester:a+reviewer:a together, and 2 of them name the key a: the steps of one key are one agent, which does one step at a time."},
		}},
	} {
		t.Run(tc.steps, func(t *testing.T) {
			if got := defaultRefusals(t, tc.steps); !slices.Equal(got, tc.want) {
				t.Fatalf("default sequence refusals = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestModelRefusalsStillNameRolesBesideAStoredJoin(t *testing.T) {
	deployment := Deployment{Roles: BuiltinRoles(), Models: []string{"m-one", "m-two"}, ModelsShown: []string{"m-one", "m-two"}}
	critic := func(model string) PlanRole { return PlanRole{Name: "critic", Type: TypeReview, Model: model} }
	for _, tc := range []struct {
		name, steps string
		critic      PlanRole
		want        []Refusal
	}{
		{name: "a key on a role of the plan of another model beside a join", steps: "implementer:a tester+reviewer critic:a acceptance:owner", critic: critic("m-two"), want: []Refusal{
			{Task: "change", Reason: "the key a names one agent for implementer at step 1 of task change and critic at step 4 of task change, whose roles run on two models (the default model, m-two); one agent runs on one model."},
		}},
		{name: "the owner on a role of the plan of another model beside a join", steps: "implementer tester+reviewer critic:owner", critic: critic("m-two"), want: []Refusal{
			{Task: "change", Reason: "step 4 of task change names critic:owner, whose model m-two is not the owner's (the default model); the owner runs on its own model."},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := oneTask("change", tc.steps)
			p.Roles = []PlanRole{tc.critic}
			got := Refusals(p, deployment)
			for _, want := range tc.want {
				if n := countRefusal(got, want); n != 1 {
					t.Errorf("the refusals of %q name %+v %d times, want once; they are %+v", tc.steps, want, n, got)
				}
			}
		})
	}
}

func countRefusal(refusals []Refusal, want Refusal) int {
	n := 0
	for _, r := range refusals {
		if r == want {
			n++
		}
	}
	return n
}
