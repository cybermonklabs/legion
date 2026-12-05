package plan

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
)

// Steps that a plan joins with `+` run together (check s2-plan of dispatch://INFRA-6539's
// Verification document). The grammar reads `tester+reviewer` as two steps, each at its own place
// and its own phase on the line, the reviewer's marked as run together with the tester's
// (Step.Together), and Written gives the plan's words back as they were given, while Words keeps
// one word for each step. A plan of one task with the steps `implementer tester+reviewer
// acceptance:owner` is taken, and so is the join in the other order. A plan with its own key on
// each joined step is refused for its keys alone (stepKey), and for no cause of the join. A plan
// that joins two steps with one key is refused, by a reason that names the task, the join and the
// key and that no release takes. A join this release does not run together, of a step of a role
// but the tester and the reviewer, is refused with a reason that names the task and the join, as
// each cause of Supported is. A `+` that stands between no two steps is outside the grammar.
//
// The controls, each alone on the file: the cut at `+` taken out of the grammar (StepWords answers
// the word whole) fails the first row, since the plan with tester+reviewer is then refused; and
// the refusal of one key on two joined steps taken out (Validate's call of joinKeyReasons) fails
// the row of the join of one key, since no refusal then names the join.
func TestStepsThatRunTogether(t *testing.T) {
	const together = "implementer tester+reviewer acceptance:owner"
	steps, err := ParseSteps(together)
	if err != nil {
		t.Fatalf("ParseSteps(%s): %v, want the steps of a join", together, err)
	}
	want := []Step{{Role: "implementer"}, {Role: "tester"}, {Role: "reviewer", Together: true}, {Role: "acceptance", Key: "owner"}}
	if !reflect.DeepEqual(steps, want) {
		t.Fatalf("ParseSteps(%s) = %+v, want %+v: the reviewer's step at its own place, run together with the tester's", together, steps, want)
	}
	if r := Refusals(Plan{Tasks: []Task{{ID: "a", Steps: steps}}}, builtin); len(r) != 0 {
		t.Fatalf("Refusals(%s) = %+v, want the plan taken", together, r)
	}
	if got, want := Written(steps), []string{"implementer", "tester+reviewer", "acceptance:owner"}; !slices.Equal(got, want) {
		t.Fatalf("Written(%s) = %q, want %q, the words as the plan gave them", together, got, want)
	}
	if got, want := Words(steps), []string{"implementer", "tester", "reviewer", "acceptance:owner"}; !slices.Equal(got, want) {
		t.Fatalf("Words(%s) = %q, want %q, one word for each step", together, got, want)
	}
	if got, want := Line(steps, true), []phase.Phase{phase.Implementing, phase.Testing, phase.Reviewing, phase.Accepting, phase.Retro, phase.Merging}; !reflect.DeepEqual(got, want) {
		t.Fatalf("Line(%s) = %v, want %v, one phase for each step", together, got, want)
	}
	for _, taken := range []string{"implementer reviewer+tester acceptance:owner", "planner implementer tester+reviewer acceptance:owner", "implementer tester+reviewer"} {
		if r := Refusals(oneTask("a", taken), builtin); len(r) != 0 {
			t.Errorf("Refusals(%s) = %+v, want the plan taken", taken, r)
		}
	}
	// A join is part of the steps a block names: a later version that joins two steps it ran one
	// after the other changes the task.
	if got := ChangedTasks(oneTask("a", "implementer tester reviewer"), oneTask("a", together)); !slices.Equal(got, []string{"a"}) {
		t.Errorf("ChangedTasks(tester reviewer, then tester+reviewer) = %q, want the task changed", got)
	}

	// Its own key on each joined step: refused for the keys alone.
	if got, want := Refusals(oneTask("a", "implementer tester:t+reviewer:r acceptance:owner"), builtin), []Refusal{
		{Task: "a", Reason: "step 2 of task a names the key t." + yet},
		{Task: "a", Reason: "step 3 of task a names the key r." + yet},
	}; !reflect.DeepEqual(got, want) {
		t.Errorf("Refusals(tester:t+reviewer:r) =\n%+v\nwant its keys alone\n%+v", got, want)
	}

	// One key on two joined steps: a reason of its own beside the keys', naming the task, the join
	// and the key, which no release takes.
	refusals := Refusals(oneTask("a", "implementer tester:k+reviewer:k acceptance:owner"), builtin)
	joinKey := slices.IndexFunc(refusals, func(r Refusal) bool { return strings.Contains(r.Reason, "tester:k+reviewer:k") })
	switch {
	case joinKey < 0:
		t.Errorf("Refusals(tester:k+reviewer:k) = %+v, want a reason that names the join", refusals)
	case refusals[joinKey] != Refusal{Task: "a", Reason: "task a runs the steps tester:k+reviewer:k together, and 2 of them name the key k: the steps of one key are one agent, which does one step at a time."}:
		t.Errorf("the refusal of one key on two joined steps = %+v, want it to name task a, the join and the key k, with no yet", refusals[joinKey])
	}

	// A join this release does not run together names the task and the join.
	withProber := Deployment{Roles: BuiltinRoles()}
	withProber.Roles["prober"] = RoleDef{Name: "prober", Type: TypeTesting, Phase: phase.Step}
	for _, tc := range []struct{ steps, join, at string }{
		{"implementer+tester reviewer acceptance:owner", "implementer+tester", "1 to 2"},
		{"implementer tester+acceptance:owner", "tester+acceptance:owner", "2 to 3"},
		{"planner+implementer tester", "planner+implementer", "1 to 2"},
		{"implementer tester+reviewer+prober", "tester+reviewer+prober", "2 to 4"},
	} {
		want := []Refusal{{Task: "a", Reason: "task a runs the steps " + tc.join + " together, at steps " + tc.at + ", and this release runs together the steps of the tester and the reviewer alone." + yet}}
		if got := Refusals(oneTask("a", tc.steps), withProber); !reflect.DeepEqual(got, want) {
			t.Errorf("Refusals(%s) =\n%+v\nwant\n%+v", tc.steps, got, want)
		}
	}

	// A `+` that joins no two steps is outside the grammar, and the refusal quotes the word.
	for _, word := range []string{"tester+", "+reviewer", "tester++reviewer", "implementer tester +reviewer", "tester+Reviewer", "tester:+reviewer"} {
		if got, err := ParseSteps(word); err == nil {
			t.Errorf("ParseSteps(%q) = %+v, want a refusal", word, got)
		} else if !strings.Contains(err.Error(), "[a-z][a-z0-9-]*") {
			t.Errorf("ParseSteps(%q) refusal %q names no grammar", word, err)
		}
	}
}
