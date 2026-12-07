package config

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/plan"
)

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
		t.Fatalf("DEMO, which names no default_steps, runs %q, want %q", plan.Written(got), plan.Written(defaults))
	}
	if got := (Project{}).RunsByDefault(); !reflect.DeepEqual(got, defaults) {
		t.Fatalf("Project{}.RunsByDefault() = %q, want %q", plan.Written(got), plan.Written(defaults))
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
		cfg, err := Load(writeConfigFile(t, defaultStepsFile("{default_steps: [implementer, tester:t+reviewer:r]}")), noEnv)
		if err != nil {
			t.Fatalf("Load(default_steps: [implementer, tester:t+reviewer:r]) = %v, want the keys taken, each naming the agent of its own step", err)
		}
		want := []plan.Step{{Role: "implementer"}, {Role: "tester", Key: "t"}, {Role: "reviewer", Key: "r", Together: true}}
		if got := cfg.Projects["ACME"].DefaultSteps; !reflect.DeepEqual(got, want) {
			t.Fatalf("DefaultSteps = %+v, want %+v", got, want)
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
