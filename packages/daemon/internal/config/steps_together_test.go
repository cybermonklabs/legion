package config

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/plan"
)

// A project's default steps join the tester and the reviewer, and a project's `default_steps`
// can join steps (check s2-plan of dispatch://INFRA-6539's Verification document). With no
// `default_steps` in the project file, the default steps are the planner, the implementer, the
// tester and the reviewer run together (`tester+reviewer`) and the owner's acceptance, and the
// settings write them so (plan.Written). The loader takes an entry that joins two steps, each at
// its own place, the second run together with the first, and an entry with its own key on each
// joined step is refused for the keys alone. An entry that joins two steps with one key is refused
// by a reason that names the task default, the join and the key; a join this release does not run
// together is refused by a reason that names the join; and a `+` that joins no two steps is outside
// the role grammar, refused by its place.
//
// The controls, each alone on the file: the cut at `+` taken out of the grammar (plan.StepWords
// answers the word whole), under which the default steps are themselves refused, and so is the
// entry tester+reviewer (the loader's own cut taken out alone: its row fails); and the refusal of
// one key on two joined steps taken out (plan's joinKeyReasons), under which no reason of the
// entry with one key names the join.
func TestStepsThatRunTogether(t *testing.T) {
	cfg, err := Load(writeConfigFile(t, defaultStepsFile("{default_steps: [implementer, tester+reviewer, acceptance:owner]}")), noEnv)
	if err != nil {
		t.Fatalf("Load(default_steps: [implementer, tester+reviewer, acceptance:owner]) = %v, want the join taken", err)
	}
	want := []plan.Step{{Role: "implementer"}, {Role: "tester"}, {Role: "reviewer", Together: true}, {Role: "acceptance", Key: "owner"}}
	if got := cfg.Projects["ACME"].RunsByDefault(); !reflect.DeepEqual(got, want) {
		t.Fatalf("ACME runs %+v, want %+v: the reviewer's step at its own place, run together with the tester's", got, want)
	}
	if got, want := plan.Written(cfg.Projects["ACME"].RunsByDefault()), []string{"implementer", "tester+reviewer", "acceptance:owner"}; !slices.Equal(got, want) {
		t.Fatalf("ACME's default steps are written %q, want %q, as the file writes them", got, want)
	}

	defaults := []plan.Step{{Role: "planner"}, {Role: "implementer"}, {Role: "tester"}, {Role: "reviewer", Together: true}, {Role: "acceptance", Key: "owner"}}
	if got := cfg.Projects["DEMO"].RunsByDefault(); !reflect.DeepEqual(got, defaults) {
		t.Fatalf("DEMO, which names no default_steps, runs %+v, want %+v", got, defaults)
	}
	if got := (Project{}).RunsByDefault(); !reflect.DeepEqual(got, defaults) {
		t.Fatalf("Project{}.RunsByDefault() = %+v, want %+v", got, defaults)
	}
	if got, want := plan.Written(defaults), []string{"planner", "implementer", "tester+reviewer", "acceptance:owner"}; !slices.Equal(got, want) {
		t.Fatalf("the default steps are written %q, want %q", got, want)
	}

	const yet = " This release of Legion does not carry it out yet."
	refused := func(t *testing.T, steps string) string {
		t.Helper()
		cfg, err := Load(writeConfigFile(t, defaultStepsFile("{default_steps: "+steps+"}")), noEnv)
		if err == nil {
			t.Fatalf("Load(default_steps: %s) = %+v, want a refusal", steps, cfg.Projects["ACME"].DefaultSteps)
		}
		if !strings.HasPrefix(err.Error(), "projects.ACME.default_steps") {
			t.Fatalf("refusal %q does not name the key", err)
		}
		return err.Error()
	}
	t.Run("its own key on each joined step", func(t *testing.T) {
		want := "projects.ACME.default_steps: step 2 of task default names the key t." + yet + " step 3 of task default names the key r." + yet
		if got := refused(t, "[implementer, tester:t+reviewer:r]"); got != want {
			t.Fatalf("Load error = %q, want the keys alone, %q", got, want)
		}
	})
	t.Run("one key on two joined steps", func(t *testing.T) {
		const reason = "task default runs the steps tester:k+reviewer:k together, and 2 of them name the key k: the steps of one key are one agent, which does one step at a time."
		if got := refused(t, "[implementer, tester:k+reviewer:k]"); !strings.Contains(got, reason) {
			t.Fatalf("Load error = %q, want it to name the task, the join and the key: %q", got, reason)
		}
	})
	t.Run("a join this release does not run together", func(t *testing.T) {
		want := "projects.ACME.default_steps: task default runs the steps implementer+tester together, at steps 1 to 2, and this release runs together the steps of the tester and the reviewer alone." + yet
		if got := refused(t, "[implementer+tester, reviewer]"); got != want {
			t.Fatalf("Load error = %q, want %q", got, want)
		}
	})
	for _, entry := range []string{`"tester+"`, `"+reviewer"`, `"tester++reviewer"`, `"tester+Reviewer"`} {
		t.Run("the entry "+entry, func(t *testing.T) {
			want := "projects.ACME.default_steps entry 2 is outside the role grammar: an entry is one step, a role or role:key, or such steps joined by +, each " + roleGrammarWords
			if got := refused(t, "[implementer, "+entry+"]"); got != want {
				t.Fatalf("Load error = %q, want %q", got, want)
			}
		})
	}
}
