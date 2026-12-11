package config

import (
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
	// A step's key names the agent that does it, so a key is taken on a role but acceptance; the
	// key owner on a role but acceptance, and any other key on acceptance, are refused below.
	keyed, err := Load(writeConfigFile(t, defaultStepsFile("{default_steps: [implementer, reviewer:r]}")), noEnv)
	if err != nil {
		t.Fatalf("Load of a key: %v", err)
	}
	if got, want := keyed.Projects["ACME"].DefaultSteps, []plan.Step{{Role: "implementer"}, {Role: "reviewer", Key: "r"}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("DefaultSteps of a key = %+v, want %+v", got, want)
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

	const yet = " This release of Legion does not carry it out yet."
	for _, tc := range []struct {
		name, value, refusal string
	}{
		{name: "no step", value: "[]", refusal: "projects.ACME.default_steps names no step"},
		{name: "a role nobody defines", value: "[implementer, reviewer, checker]",
			refusal: "projects.ACME.default_steps: step 3 of task default names the role checker, which neither the deployment nor the plan defines."},
		{name: "a step that reads a pull request before the implementer", value: "[reviewer, implementer]",
			refusal: "projects.ACME.default_steps: step 1 of task default names reviewer, and no step before it names the role implementer, whose pull request reviewer reads; a role of this deployment that reports pass or fail needs none." + yet},
		{name: "a cause of each check", value: "[checker, reviewer]",
			refusal: "projects.ACME.default_steps: task default has no step implementer and needs no task, so its steps have no work to read." + yet +
				" step 1 of task default names the role checker, which neither the deployment nor the plan defines."},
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
}

// `default_steps` holds the refusals a first plan of the one task `default` gets, those that R24
// of the root brings among them, so the steps a task that names none runs hold a step that attests
// their implementation whose agent made none of it: the plan's checks read such a task as one that
// implements and attests itself (plan.Attested). A list with no step that attests, and a list whose
// step that attests names the implementer's key, are each refused naming the key, with the plan's
// reason; today's line, written out or named by no `default_steps`, loads. The control is the
// refusal of an implementation task that no step attests taken out of plan.attestationRefusals,
// under which the first two rows load.
func TestDefaultStepsWithNoStepThatAttestsTheirImplementationAreRefused(t *testing.T) {
	t.Parallel()
	const unattested = "projects.ACME.default_steps: task default has a step of the type implementation, and no step of the plan attests it: " +
		"each implementation task needs a step of the type testing or review that attests it, in its own steps or in a task that needs it."
	for _, tc := range []struct {
		name, value, refusal string
	}{
		{name: "the implementer alone", value: "[implementer]", refusal: unattested},
		{name: "a planner, the implementer and the owner's acceptance, which attests nothing", value: "[planner, implementer, acceptance:owner]", refusal: unattested},
		{name: "a reviewer of the implementer's key", value: "[implementer:k, reviewer:k]",
			refusal: "projects.ACME.default_steps: step 2 of task default, reviewer:k, attests task default, whose implementation step names the same key k: " +
				"an agent attests no work that it made, so the step needs another key, or none for a fresh agent."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := Load(writeConfigFile(t, defaultStepsFile("{default_steps: "+tc.value+"}")), noEnv)
			if err == nil || err.Error() != tc.refusal {
				t.Fatalf("Load of default_steps %s: error = %v, want %q", tc.value, err, tc.refusal)
			}
		})
	}
	cfg, err := Load(writeConfigFile(t, defaultStepsFile("{default_steps: [planner, implementer, tester, reviewer, acceptance:owner]}")), noEnv)
	if err != nil {
		t.Fatalf("Load of today's line as default_steps: %v", err)
	}
	if got := cfg.Projects["ACME"].DefaultSteps; !reflect.DeepEqual(got, todaysSteps(t)) {
		t.Fatalf("ACME.DefaultSteps = %+v, want today's line %+v", got, todaysSteps(t))
	}
	if got := cfg.Projects["DEMO"].RunsByDefault(); !reflect.DeepEqual(got, todaysSteps(t)) {
		t.Fatalf("DEMO, which names no default_steps, runs %+v, want today's line", got)
	}
}

// ownerKeyedSteps is a plan's steps that name role with the key owner, which this release does
// not carry out for any role but acceptance: implementer role:owner, or role:owner reviewer for an
// implementation role, so the plan's one cause is that key.
func ownerKeyedSteps(role string, typ plan.Type) []string {
	if typ == plan.TypeImplementation {
		return []string{role + ":owner", "reviewer"}
	}
	return []string{"implementer", role + ":owner"}
}

// Each plan this release does not carry out yet is refused as a project's default_steps, with
// the words "does not carry it out yet" and no configuration loaded: one plan for each family the
// release refuses (plan.Supported), (a) a key owner on a role but acceptance, one row for each role
// plan.BuiltinRoles lists but acceptance, built from the roles themselves so that a new role gets
// its row (ownerKeyedSteps), (b1) acceptance with no key, (b2) acceptance with another key, (c) no
// step implementer, (d) a review step before any implementer and (f) an acceptance with no step
// before it. A project's default_steps names no role a plan defines, and readDefaultSteps judges
// default_steps against Legion's own roles alone (plan.BuiltinRoles), so a role of `roles` named
// there is refused as one nobody defines: family (a) has no row of either.
//
// The control: the causes of these families deleted from plan.stepReasons, on a scratch copy, make
// each row load.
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
		family{name: "a review step before any implementer", value: "[reviewer, implementer]"},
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
