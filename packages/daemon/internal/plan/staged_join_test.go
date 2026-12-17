package plan

import (
	"slices"
	"strings"
	"testing"
)

func TestAJoinIsRefusedUntilJoinsAreEnabled(t *testing.T) {
	for _, joined := range []string{"tester+reviewer", "reviewer+tester"} {
		t.Run(joined, func(t *testing.T) {
			refusals := Refusals(oneTask("change", "implementer "+joined+" acceptance:owner"), builtin)
			want := []Refusal{{Task: "change", Reason: "task change runs the steps " + joined + " together, at steps 2 to 3." + notYet}}
			if joined == "reviewer+tester" {
				want = append(want, Refusal{Task: "change", Reason: "task change runs the steps reviewer+tester together, at steps 2 to 3, " +
					"and this release runs a join that holds the tester's step only where that step comes first." + notYet})
			}
			if !slices.Equal(refusals, want) {
				t.Fatalf("joined plan refusals = %+v, want %+v: for task change, naming the task and the join, and the order of a join the tester does not lead", refusals, want)
			}
			if got := Refusals(oneTask("change", "implementer "+strings.ReplaceAll(joined, "+", " ")+" acceptance:owner"), builtin); len(got) != 0 {
				t.Fatalf("otherwise identical serial plan refused: %+v", got)
			}
		})
	}
}

// A join stands at the phase of its first step, and the testing move decides the tester's step
// only where it stands at testing, so a join that holds the tester's step is refused unless that
// step comes first: reviewer+tester has the cause, and tester+reviewer, the control, has none.
func TestAJoinTheTestersStepDoesNotLeadIsRefused(t *testing.T) {
	const why = ", and this release runs a join that holds the tester's step only where that step comes first."
	want := Refusal{Task: "change", Reason: "task change runs the steps reviewer+tester together, at steps 2 to 3" + why + notYet}
	if got := Refusals(oneTask("change", "implementer reviewer+tester acceptance:owner"), builtin); countRefusal(got, want) != 1 {
		t.Fatalf("the refusals of reviewer+tester are %+v, want them to name %+v once", got, want)
	}
	if got := Refusals(oneTask("change", "implementer tester+reviewer acceptance:owner"), builtin); slices.ContainsFunc(got, func(r Refusal) bool {
		return strings.Contains(r.Reason, why)
	}) {
		t.Fatalf("the refusals of tester+reviewer are %+v, want none for the order of its steps", got)
	}
}

// A plan that joins steps and defines a role of its own is refused for each cause it has, as a
// plan with either alone is: a join this release does not run (joinOff); a join of a role of the
// plan, which runs together with no step whatever its type, the review its own (joinRole); two
// steps of one join on one key, which are one agent doing one step at a time (joinKey); and a key
// whose steps beside the join name a role of the plan on another model than its first step's role,
// and the owner on a role of the plan of another model (agentModel). Each reason is named once,
// with the task, the join or the key, and the steps it is about.
func TestAJoinBesideARoleOfThePlanIsRefusedForEachCause(t *testing.T) {
	deployment := Deployment{Roles: BuiltinRoles(), Models: []string{"m-one", "m-two"}, ModelsShown: []string{"m-one", "m-two"}}
	critic := func(model string) PlanRole { return PlanRole{Name: "critic", Type: TypeReview, Model: model} }
	for _, tc := range []struct {
		name, steps string
		critic      PlanRole
		want        []Refusal
	}{
		{name: "a join of a role of the plan", steps: "implementer tester+critic acceptance:owner", critic: critic(""), want: []Refusal{
			{Task: "change", Reason: "task change runs the steps tester+critic together, at steps 2 to 3." + notYet},
			{Task: "change", Reason: "task change runs the steps tester+critic together, at steps 2 to 3, and this release runs together the steps of the tester and the reviewer alone." + notYet},
		}},
		{name: "one key on two steps of a join beside a role of the plan", steps: "implementer tester:a+reviewer:a critic acceptance:owner", critic: critic(""), want: []Refusal{
			{Task: "change", Reason: "task change runs the steps tester:a+reviewer:a together, at steps 2 to 3." + notYet},
			{Task: "change", Reason: "task change runs the steps tester:a+reviewer:a together, and 2 of them name the key a: the steps of one key are one agent, which does one step at a time."},
		}},
		{name: "a key on a role of the plan of another model beside a join", steps: "implementer:a tester+reviewer critic:a acceptance:owner", critic: critic("m-two"), want: []Refusal{
			{Task: "change", Reason: "task change runs the steps tester+reviewer together, at steps 2 to 3." + notYet},
			{Task: "change", Reason: "the key a names one agent for implementer at step 1 of task change and critic at step 4 of task change, whose roles run on two models (the default model, m-two); one agent runs on one model."},
		}},
		{name: "the owner on a role of the plan of another model beside a join", steps: "implementer tester+reviewer critic:owner", critic: critic("m-two"), want: []Refusal{
			{Task: "change", Reason: "task change runs the steps tester+reviewer together, at steps 2 to 3." + notYet},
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

// countRefusal is how many times refusals names want.
func countRefusal(refusals []Refusal, want Refusal) int {
	n := 0
	for _, r := range refusals {
		if r == want {
			n++
		}
	}
	return n
}
