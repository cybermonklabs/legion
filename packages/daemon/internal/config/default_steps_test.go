package config

import (
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/plan"
)

// defaultStepsFile is minimalFile with a second project, ACME, whose block is acme.
func defaultStepsFile(acme string) string {
	return strings.Replace(minimalFile, "  DEMO: {}\n", "  DEMO: {}\n  ACME: "+acme+"\n", 1)
}

// todaysSteps is today's line up to the owner's acceptance, as a plan writes it.
func todaysSteps(t *testing.T) []plan.Step {
	t.Helper()
	steps, err := plan.ParseSteps("planner implementer tester reviewer acceptance:owner")
	if err != nil {
		t.Fatalf("ParseSteps: %v", err)
	}
	return steps
}

// A project that names no `default_steps` runs today's line up to the owner's acceptance,
// and so does a Project the loader never read, such as one a test builds, since the unset field
// resolves to that line rather than to no step.
func TestDefaultStepsDefaultToTodaysLine(t *testing.T) {
	cfg, err := Load(writeConfigFile(t, defaultStepsFile("{}")), noEnv)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	for _, key := range []string{"ACME", "DEMO"} {
		project := cfg.Projects[key]
		if project.DefaultSteps != nil {
			t.Fatalf("%s.DefaultSteps = %+v, want the unset field", key, project.DefaultSteps)
		}
		if got := project.RunsByDefault(); !reflect.DeepEqual(got, todaysSteps(t)) {
			t.Fatalf("%s.RunsByDefault() = %+v, want %+v", key, got, todaysSteps(t))
		}
	}
	if got := (Project{}).RunsByDefault(); !reflect.DeepEqual(got, todaysSteps(t)) {
		t.Fatalf("Project{}.RunsByDefault() = %+v, want today's line", got)
	}
	// Each answer is the caller's own: changing one leaves the next whole.
	first := (Project{}).RunsByDefault()
	first[0].Role = "changed"
	if got := (Project{}).RunsByDefault(); got[0].Role != "planner" {
		t.Fatalf("a caller that changed one answer changed the next: %+v", got)
	}
}

// `default_steps` is read with the plan's grammar and held to the checks a plan of one task with
// those steps passes, so the steps a task with none runs are steps Legion carries out. Each
// refusal names the key, then gives each reason of each check, in the plan's own words; an entry
// outside the role grammar is refused by its place, never as written, since it can be a token.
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
	// A step's key names the agent that does it, on any role, and the steps of one key are one
	// agent; the key owner names the owner of the task. A role stands at two steps.
	for _, tc := range []struct {
		value string
		want  []plan.Step
	}{
		{"[implementer, reviewer:r]", []plan.Step{{Role: "implementer"}, {Role: "reviewer", Key: "r"}}},
		{"[implementer, acceptance:r]", []plan.Step{{Role: "implementer"}, {Role: "acceptance", Key: "r"}}},
		{"[implementer:owner, reviewer]", []plan.Step{{Role: "implementer", Key: "owner"}, {Role: "reviewer"}}},
		{"[implementer, reviewer, reviewer]", []plan.Step{{Role: "implementer"}, {Role: "reviewer"}, {Role: "reviewer"}}},
	} {
		keyed, err := Load(writeConfigFile(t, defaultStepsFile("{default_steps: "+tc.value+"}")), noEnv)
		if err != nil {
			t.Fatalf("Load of %s: %v", tc.value, err)
		}
		if got := keyed.Projects["ACME"].DefaultSteps; !reflect.DeepEqual(got, tc.want) {
			t.Fatalf("DefaultSteps of %s = %+v, want %+v", tc.value, got, tc.want)
		}
	}

	// The steps in another order than today's load as the list writes them.
	cfg, err = Load(writeConfigFile(t, defaultStepsFile("{default_steps: [implementer, reviewer, tester]}")), noEnv)
	if err != nil {
		t.Fatalf("Load([implementer, reviewer, tester]): %v", err)
	}
	want = []plan.Step{{Role: "implementer"}, {Role: "reviewer"}, {Role: "tester"}}
	if got := cfg.Projects["ACME"].DefaultSteps; !reflect.DeepEqual(got, want) {
		t.Fatalf("DefaultSteps = %+v, want %+v", got, want)
	}

	// An entry is split at white space as the plan splits its steps, so a quoted entry with white
	// space around its role is that one step.
	cfg, err = Load(writeConfigFile(t, defaultStepsFile(`{default_steps: ["implementer ", reviewer]}`)), noEnv)
	if err != nil {
		t.Fatalf(`Load(["implementer ", reviewer]): %v`, err)
	}
	want = []plan.Step{{Role: "implementer"}, {Role: "reviewer"}}
	if got := cfg.Projects["ACME"].DefaultSteps; !reflect.DeepEqual(got, want) {
		t.Fatalf("DefaultSteps = %+v, want %+v", got, want)
	}

	for _, tc := range []struct {
		name, value, refusal string
	}{
		{name: "no step", value: "[]", refusal: "projects.ACME.default_steps names no step"},
		{name: "a role nobody defines", value: "[implementer, checker]",
			refusal: "projects.ACME.default_steps: step 2 of task default names the role checker, which neither the deployment nor the plan defines."},
		{name: "a word outside the grammar", value: "[implementer, Reviewer]",
			refusal: "projects.ACME.default_steps entry 2 is outside the role grammar: an entry is one step, a role or role:key, each " + roleGrammarWords},
		{name: "a key outside the grammar", value: "[implementer, acceptance:Owner]",
			refusal: "projects.ACME.default_steps entry 2 is outside the role grammar: an entry is one step, a role or role:key, each " + roleGrammarWords},
		{name: "two steps in one entry", value: `["implementer reviewer"]`,
			refusal: "projects.ACME.default_steps entry 1 is outside the role grammar: an entry is one step, a role or role:key, each " + roleGrammarWords},
		{name: "a word, not a list", value: "implementer",
			refusal: "projects.ACME.default_steps must be an array of non-empty strings"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Load(writeConfigFile(t, defaultStepsFile("{default_steps: "+tc.value+"}")), noEnv)
			if err == nil || err.Error() != tc.refusal {
				t.Fatalf("Load error = %v, want %q", err, tc.refusal)
			}
			if !strings.HasPrefix(err.Error(), "projects.ACME.default_steps") {
				t.Fatalf("refusal %q does not name the key", err)
			}
		})
	}
	// Each cause gets its own sentence, under the one key.
	_, err = Load(writeConfigFile(t, defaultStepsFile("{default_steps: [checker, reviewer, prober]}")), noEnv)
	if err == nil || !strings.HasPrefix(err.Error(), "projects.ACME.default_steps") || !strings.Contains(err.Error(), "role checker") || !strings.Contains(err.Error(), "role prober") {
		t.Fatalf("Load error = %v, want the refusal of projects.ACME.default_steps naming the roles checker and prober", err)
	}
}

// ownerKeyedSteps is a list of steps that name role with the key owner, which the release before
// refused for any role but acceptance: implementer role:owner, or role:owner reviewer for an
// implementation role, so the list's one step of that family is the owner's.
func ownerKeyedSteps(role string, typ plan.Type) []string {
	if typ == plan.TypeImplementation {
		return []string{role + ":owner", "reviewer"}
	}
	return []string{"implementer", role + ":owner"}
}

// deploymentRolesBody is the `roles` of the inventory's configuration: checker, a role of the
// deployment that does testing work, and coder, one that does implementation work.
const deploymentRolesBody = "roles: {checker: {type: testing, prompt_file: checker.md}, coder: {type: implementation, prompt_file: coder.md}}\n"

// Each list of steps of one task that the release before refused is taken as a project's
// default_steps, and loads as the list writes it: one list for each family that release refused,
// (a) a key owner on a role but acceptance, one row for each role the deployment gives a step but
// acceptance, Legion's own (plan.BuiltinRoles) and the configuration's, checker and coder, built
// from the deployment the loader reads so that a new role gets its row (ownerKeyedSteps), (b1)
// acceptance with no key, (b2) acceptance with another key, (c) no step implementer, (d) a review
// step before any implementer, (e) coder, a role of the type implementation, after the
// implementer, and (f) an acceptance with no step before it. A project's default_steps names no
// role a plan defines, so family (a) has no row of one. A list that names a role the loader does
// not know is still refused.
//
// The control: the release before's step checks (its plan.stepReasons and their call) put back on
// a scratch copy refuse each row with that release's reasons.
func TestEachDefaultStepsOfOneTaskIsTaken(t *testing.T) {
	t.Parallel()
	load := func(t *testing.T, steps []string) (Config, error) {
		t.Helper()
		return Load(configFileWith(t, defaultStepsFile("{default_steps: ["+strings.Join(steps, ", ")+"]}")+deploymentRolesBody, "checker.md", "coder.md"), noEnv)
	}
	known, err := load(t, []string{"implementer"})
	if err != nil {
		t.Fatalf("Load of the inventory's configuration: %v", err)
	}
	roles := known.Deployment().Roles
	for _, name := range []string{"checker", "coder"} {
		if _, ok := roles[name]; !ok {
			t.Fatalf("the deployment the loader reads holds no role %s: %v", name, roles)
		}
	}
	type family struct {
		name  string
		steps []string
	}
	var families []family
	for _, name := range slices.Sorted(maps.Keys(roles)) {
		if name != "acceptance" {
			families = append(families, family{name: "the key owner on " + name, steps: ownerKeyedSteps(name, roles[name].Type)})
		}
	}
	families = append(families,
		family{name: "acceptance with no key", steps: []string{"implementer", "reviewer", "acceptance"}},
		family{name: "acceptance with another key", steps: []string{"implementer", "reviewer", "acceptance:x"}},
		family{name: "no step implementer", steps: []string{"tester"}},
		family{name: "a review step before any implementer", steps: []string{"reviewer", "implementer"}},
		family{name: "a step of the type implementation after the implementer", steps: []string{"implementer", "coder"}},
		family{name: "an acceptance with no step before it", steps: []string{"acceptance"}},
	)
	for _, tc := range families {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			want, err := plan.ParseSteps(strings.Join(tc.steps, " "))
			if err != nil {
				t.Fatalf("ParseSteps(%v): %v", tc.steps, err)
			}
			cfg, err := load(t, tc.steps)
			if err != nil {
				t.Fatalf("Load of default_steps %v: %v, want it taken", tc.steps, err)
			}
			if got := cfg.Projects["ACME"].DefaultSteps; !reflect.DeepEqual(got, want) {
				t.Fatalf("DefaultSteps of %v = %+v, want %+v", tc.steps, got, want)
			}
		})
	}
	t.Run("a role the loader does not know", func(t *testing.T) {
		t.Parallel()
		const want = "projects.ACME.default_steps: step 2 of task default names the role ghost, which neither the deployment nor the plan defines."
		if _, err := load(t, []string{"implementer", "ghost"}); err == nil || err.Error() != want {
			t.Fatalf("Load of default_steps [implementer, ghost] = %v, want %q", err, want)
		}
	})
}
