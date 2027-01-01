package config

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/plan"
)

func defaultStepsFile(acme string) string {
	return strings.Replace(minimalFile, "  DEMO: {}\n", "  DEMO: {}\n  ACME: "+acme+"\n", 1)
}

func todaysSteps(t *testing.T) []plan.Step {
	t.Helper()
	steps, err := plan.ParseSteps("planner implementer tester reviewer acceptance:owner")
	if err != nil {
		t.Fatalf("ParseSteps: %v", err)
	}
	return steps
}

func TestTheDefaultStepsStaySerialUntilJoinsAreEnabled(t *testing.T) {
	cfg, err := Load(writeConfigFile(t, defaultStepsFile("{}")), noEnv)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	want := []plan.Step{{Role: "planner"}, {Role: "implementer"}, {Role: "tester"}, {Role: "reviewer"}, {Role: "acceptance", Key: "owner"}}
	for _, key := range []string{"ACME", "DEMO"} {
		project := cfg.Projects[key]
		if project.DefaultSteps != nil {
			t.Fatalf("%s.DefaultSteps = %+v, want the unset field", key, project.DefaultSteps)
		}
		if got := project.RunsByDefault(); !reflect.DeepEqual(got, want) {
			t.Fatalf("%s.RunsByDefault() = %#v, want the five serial default steps %#v", key, got, want)
		}
	}
	if got := (Project{}).RunsByDefault(); !reflect.DeepEqual(got, want) {
		t.Fatalf("Project{}.RunsByDefault() = %#v, want the five serial default steps %#v", got, want)
	}
	first := (Project{}).RunsByDefault()
	first[0].Role = "changed"
	if got := (Project{}).RunsByDefault(); got[0].Role != "planner" {
		t.Fatalf("a caller that changed one answer changed the next: %+v", got)
	}
}

func TestDefaultStepsAreReadAndRefused(t *testing.T) {
	cfg, err := Load(writeConfigFile(t, defaultStepsFile("{default_steps: [implementer, reviewer]}")), noEnv)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	want := []plan.Step{{Role: "implementer"}, {Role: "reviewer"}}
	if got := cfg.Projects["ACME"].DefaultSteps; !reflect.DeepEqual(got, want) {
		t.Fatalf("DefaultSteps = %+v, want %+v", got, want)
	}
	if got := cfg.Projects["ACME"].RunsByDefault(); !reflect.DeepEqual(got, want) {
		t.Fatalf("RunsByDefault() = %+v, want %+v", got, want)
	}
	if got := cfg.Projects["DEMO"].RunsByDefault(); !reflect.DeepEqual(got, todaysSteps(t)) {
		t.Fatalf("DEMO, which names none, runs %+v, want today's line", got)
	}
	keyed, err := Load(writeConfigFile(t, defaultStepsFile("{default_steps: [implementer, reviewer:r]}")), noEnv)
	if err != nil {
		t.Fatalf("Load of a key: %v", err)
	}
	if got, want := keyed.Projects["ACME"].DefaultSteps, []plan.Step{{Role: "implementer"}, {Role: "reviewer", Key: "r"}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("DefaultSteps of a key = %+v, want %+v", got, want)
	}

	cfg, err = Load(writeConfigFile(t, defaultStepsFile("{default_steps: [implementer, reviewer, tester]}")), noEnv)
	if err != nil {
		t.Fatalf("Load([implementer, reviewer, tester]): %v", err)
	}
	want = []plan.Step{{Role: "implementer"}, {Role: "reviewer"}, {Role: "tester"}}
	if got := cfg.Projects["ACME"].DefaultSteps; !reflect.DeepEqual(got, want) {
		t.Fatalf("DefaultSteps = %+v, want %+v", got, want)
	}

	cfg, err = Load(writeConfigFile(t, defaultStepsFile(`{default_steps: ["implementer ", reviewer]}`)), noEnv)
	if err != nil {
		t.Fatalf(`Load(["implementer ", reviewer]): %v`, err)
	}
	want = []plan.Step{{Role: "implementer"}, {Role: "reviewer"}}
	if got := cfg.Projects["ACME"].DefaultSteps; !reflect.DeepEqual(got, want) {
		t.Fatalf("DefaultSteps = %+v, want %+v", got, want)
	}

	const yet = " This release of Legion does not carry it out yet."
	const legions = "which is none of the roles of Legion's a project's default steps may name (planner, implementer, tester, reviewer, acceptance)."
	for _, tc := range []struct {
		name, value, roleTypes, refusal string
	}{
		{name: "no step", value: "[]", refusal: "projects.ACME.default_steps names no step"},
		{name: "a role nobody defines", value: "[implementer, checker, reviewer]",
			refusal: "projects.ACME.default_steps: step 2 of task default names the role checker, " + legions},
		{name: "a declared role type does not define a checker role", value: "[implementer, checker]", roleTypes: "role_types: [checker]\n",
			refusal: "projects.ACME.default_steps: step 2 of task default names the role checker, " + legions},
		{name: "a step that reads a pull request before the implementer", value: "[reviewer, implementer, tester]",
			refusal: "projects.ACME.default_steps: step 1 of task default names reviewer, and no step before it names the role implementer, whose pull request reviewer reads; a role of the issue's plan that reports pass or fail needs none." + yet},
		{name: "a cause of each check", value: "[checker, reviewer]",
			refusal: "projects.ACME.default_steps: task default has no step implementer and needs no task, so its steps have no work to read." + yet +
				" step 1 of task default names the role checker, " + legions},
		{name: "the key owner on a role but acceptance", value: "[implementer:owner, reviewer]",
			refusal: "projects.ACME.default_steps: step 1 of task default names the key owner." + yet},
		{name: "a key on acceptance but owner", value: "[implementer, reviewer, acceptance:r]",
			refusal: "projects.ACME.default_steps: step 3 of task default names the key r." + yet},
		{name: "a word outside the grammar", value: "[implementer, Reviewer]",
			refusal: "projects.ACME.default_steps entry 2 is outside the role grammar: an entry is one step, a role or role:key, each " + roleGrammarWords},
		{name: "a key outside the grammar", value: "[implementer, acceptance:Owner]",
			refusal: "projects.ACME.default_steps entry 2 is outside the role grammar: an entry is one step, a role or role:key, each " + roleGrammarWords},
		{name: "two steps in one entry", value: `["implementer reviewer"]`,
			refusal: "projects.ACME.default_steps entry 1 is outside the role grammar: an entry is one step, a role or role:key, each " + roleGrammarWords},
		{name: "a join with a word outside the grammar", value: "[implementer, tester+Reviewer]",
			refusal: "projects.ACME.default_steps entry 2 is outside the role grammar: an entry is one step, a role or role:key, each " + roleGrammarWords},
		{name: "a word, not a list", value: "implementer",
			refusal: "projects.ACME.default_steps must be an array of non-empty strings"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Load(writeConfigFile(t, defaultStepsFile("{default_steps: "+tc.value+"}")+tc.roleTypes), noEnv)
			if err == nil || err.Error() != tc.refusal {
				t.Fatalf("Load error = %v, want %q", err, tc.refusal)
			}
			if !strings.HasPrefix(err.Error(), "projects.ACME.default_steps") {
				t.Fatalf("refusal %q does not name the key", err)
			}
		})
	}
}

func TestDefaultStepsRequireAttestation(t *testing.T) {
	for _, tc := range []struct {
		name, value string
		refused     bool
	}{
		{name: "built-in default", value: "{}"},
		{name: "reviewer", value: "{default_steps: [implementer, reviewer, acceptance:owner]}"},
		{name: "tester", value: "{default_steps: [implementer, tester, acceptance:owner]}"},
		{name: "acceptance only", value: "{default_steps: [implementer, acceptance:owner]}", refused: true},
		{name: "implementer alone", value: "{default_steps: [implementer]}", refused: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := writeConfigFile(t, defaultStepsFile(tc.value))
			const want = "projects.ACME.default_steps: task implementer has no testing or review task that attests it. Add a tester or reviewer step after it."
			cfg, err := Load(path, noEnv)
			if err != nil {
				t.Fatalf("runtime load: %v", err)
			}
			if tc.refused && !slices.Equal(cfg.Warnings, []string{want}) || !tc.refused && len(cfg.Warnings) != 0 {
				t.Errorf("runtime load warnings = %q, unchecked = %t", cfg.Warnings, tc.refused)
			}
			_, err = LoadForConfigCheck(path, noEnv)
			if tc.refused && (err == nil || err.Error() != want) || !tc.refused && err != nil {
				t.Errorf("config check load = %v, unchecked = %t", err, tc.refused)
			}
			if _, err := LoadForValidation(path, noEnv); err != nil {
				t.Errorf("boot probe load: %v", err)
			}
		})
	}
}

func ownerKeyedSteps(role string, typ plan.Type) []string {
	if typ == plan.TypeImplementation {
		return []string{role + ":owner", "reviewer"}
	}
	attester := "tester"
	if role == attester {
		attester = "reviewer"
	}
	return []string{"implementer", role + ":owner", attester}
}

func TestEachDefaultStepsThisReleaseDoesNotCarryOutYetIsRefused(t *testing.T) {
	roles := plan.BuiltinRoles()
	names := make([]string, 0, len(roles))
	for name := range roles {
		names = append(names, name)
	}
	slices.Sort(names)
	type family struct{ name, value string }
	var families []family
	for _, name := range names {
		if name == "acceptance" {
			continue
		}
		families = append(families, family{name: "the key owner on " + name,
			value: "[" + strings.Join(ownerKeyedSteps(name, roles[name].Type), ", ") + "]"})
	}
	families = append(families,
		family{name: "acceptance with no key", value: "[implementer, reviewer, acceptance]"},
		family{name: "acceptance with another key", value: "[implementer, reviewer, acceptance:x]"},
		family{name: "no step implementer", value: "[tester]"},
		family{name: "a review step before any implementer", value: "[reviewer, implementer, tester]"},
		family{name: "an acceptance with no step before it", value: "[acceptance]"},
	)
	for _, tc := range families {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := Load(writeConfigFile(t, defaultStepsFile("{default_steps: "+tc.value+"}")), noEnv)
			if err == nil || !strings.Contains(err.Error(), "does not carry it out yet") || !strings.HasPrefix(err.Error(), "projects.ACME.default_steps") {
				t.Fatalf("Load of default_steps %s = %+v, %v; want the refusal of a plan this release does not carry out yet", tc.value, cfg, err)
			}
		})
	}
}
