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

// todaysSteps is the default steps of this release as a plan writes them: today's line up to the
// owner's acceptance, with the tester before the reviewer.
func todaysSteps(t *testing.T) []plan.Step {
	t.Helper()
	steps, err := plan.ParseSteps("planner implementer tester reviewer acceptance:owner")
	if err != nil {
		t.Fatalf("ParseSteps: %v", err)
	}
	return steps
}

// A missing default_steps keeps each of the five steps separate, both through the loader and
// through a zero Project. Each returned slice belongs to its caller.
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
	keyed, err := Load(writeConfigFile(t, defaultStepsFile("{default_steps: [implementer:owner, reviewer:r, acceptance:owner]}")), noEnv)
	if err != nil {
		t.Fatalf("Load of a key: %v", err)
	}
	if got, want := keyed.Projects["ACME"].DefaultSteps, []plan.Step{{Role: "implementer", Key: "owner"}, {Role: "reviewer", Key: "r"}, {Role: "acceptance", Key: "owner"}}; !reflect.DeepEqual(got, want) {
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

	// The owner's acceptance may stand before the implementer and again last.
	cfg, err = Load(writeConfigFile(t, defaultStepsFile("{default_steps: [acceptance:owner, implementer, reviewer, acceptance:owner]}")), noEnv)
	if err != nil {
		t.Fatalf("Load([acceptance:owner, implementer, reviewer, acceptance:owner]): %v", err)
	}
	want = []plan.Step{{Role: "acceptance", Key: "owner"}, {Role: "implementer"}, {Role: "reviewer"}, {Role: "acceptance", Key: "owner"}}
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
	const legions = "which is none of the roles of Legion's a project's default steps may name (planner, implementer, tester, reviewer, acceptance)."
	for _, tc := range []struct {
		name, value, refusal string
	}{
		{name: "no step", value: "[]", refusal: "projects.ACME.default_steps names no step"},
<<<<<<< HEAD
		{name: "a role nobody defines", value: "[implementer, checker, reviewer]",
			refusal: "projects.ACME.default_steps: step 2 of task default names the role checker, which neither the deployment nor the plan defines."},
		{name: "a step that reads a pull request before the implementer", value: "[reviewer, implementer, tester]",
			refusal: "projects.ACME.default_steps: step 1 of task default names reviewer, and no step before it names the role implementer, whose pull request reviewer reads; a role of this deployment that reports pass or fail needs none." + yet},
||||||| merged common ancestors
		{name: "a role nobody defines", value: "[implementer, checker]",
			refusal: "projects.ACME.default_steps: step 2 of task default names the role checker, which neither the deployment nor the plan defines."},
		{name: "a step that reads a pull request before the implementer", value: "[reviewer, implementer]",
			refusal: "projects.ACME.default_steps: step 1 of task default names reviewer, and no step before it names the role implementer, whose pull request reviewer reads; a role of this deployment that reports pass or fail needs none." + yet},
=======
		{name: "a role nobody defines", value: "[implementer, checker]",
			refusal: "projects.ACME.default_steps: step 2 of task default names the role checker, " + legions},
		{name: "a step that reads a pull request before the implementer", value: "[reviewer, implementer]",
			refusal: "projects.ACME.default_steps: step 1 of task default names reviewer before step 2 (implementer), its last implementation step; a test or review there must run again at the final head." + yet},
>>>>>>> b1118023d0dfbe5caf20db192dcf60da7b524cf3
		{name: "a cause of each check", value: "[checker, reviewer]",
			refusal: "projects.ACME.default_steps: task default has no step implementer and needs no task, so its steps have no work to read." + yet +
<<<<<<< HEAD
				" step 1 of task default names the role checker, which neither the deployment nor the plan defines."},
		{name: "a key on acceptance but owner", value: "[implementer, reviewer, acceptance:r]",
			refusal: "projects.ACME.default_steps: step 3 of task default names the key r." + yet},
||||||| merged common ancestors
				" step 1 of task default names the role checker, which neither the deployment nor the plan defines."},
		{name: "the key owner on a role but acceptance", value: "[implementer:owner, reviewer]",
			refusal: "projects.ACME.default_steps: step 1 of task default names the key owner." + yet},
		{name: "a key on acceptance but owner", value: "[implementer, acceptance:r]",
			refusal: "projects.ACME.default_steps: step 2 of task default names the key r." + yet},
=======
				" step 1 of task default names the role checker, " + legions},
		{name: "the key owner on a role but acceptance", value: "[implementer:owner, reviewer]",
			refusal: "projects.ACME.default_steps: step 1 of task default names the key owner." + yet},
		{name: "a key on acceptance but owner", value: "[implementer, acceptance:r]",
			refusal: "projects.ACME.default_steps: step 2 of task default names the key r." + yet},
>>>>>>> b1118023d0dfbe5caf20db192dcf60da7b524cf3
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

// Default steps that leave the task default with no step that attests its work load, and the
// loader warns of them (Config.Warnings, which boot logs and `legion config check` prints): one
// line naming the key, that a tester or reviewer step goes after the last step of the type
// implementation, and that a later release refuses them. It names no task that needs default,
// since a list of steps holds none. The control is Legion's own default steps and implementer then
// reviewer, each of which loads with no such line.
func TestDefaultStepsNoStepAttestsAreTakenAndWarnedOf(t *testing.T) {
	const warned = "projects.ACME.default_steps: no step attests the work of the task default: add a tester or reviewer step after the last step of the type implementation. " +
		"A later release refuses these default steps."
	cfg, err := Load(writeConfigFile(t, defaultStepsFile("{default_steps: [implementer]}")), noEnv)
	if err != nil {
		t.Fatalf("Load([implementer]) = %v, want it taken", err)
	}
	if !slices.Contains(cfg.Warnings, warned) {
		t.Fatalf("Warnings = %q, want the line %q", cfg.Warnings, warned)
	}
	if got := cfg.Projects["ACME"].DefaultSteps; !reflect.DeepEqual(got, []plan.Step{{Role: "implementer"}}) {
		t.Fatalf("DefaultSteps = %+v, want the implementer alone", got)
	}
	for _, value := range []string{"{}", "{default_steps: [planner, implementer, tester, reviewer, acceptance:owner]}", "{default_steps: [implementer, reviewer]}"} {
		cfg, err := Load(writeConfigFile(t, defaultStepsFile(value)), noEnv)
		if err != nil {
			t.Fatalf("Load(%s) = %v", value, err)
		}
		if slices.ContainsFunc(cfg.Warnings, func(line string) bool { return strings.Contains(line, "no step attests") }) {
			t.Fatalf("Load(%s) warned %q, want no line of attestation", value, cfg.Warnings)
		}
	}
}

// ownerKeyedSteps is a plan's steps that name role with the key owner, which this release does
// not carry out for any role but acceptance: implementer role:owner and a step after it that
// attests the implementer's work (the tester, or the reviewer where role is the tester), since a
// step of the key owner attests nothing, or role:owner reviewer for an implementation role, so the
// plan's one cause is that key.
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

// Each plan this release does not carry out yet is refused as a project's default_steps, with
// the words "does not carry it out yet" and no configuration loaded: one plan for each family the
// release refuses (plan.Supported), (a) a key owner on a role but acceptance, one row for each role
// plan.BuiltinRoles lists but acceptance, built from the roles themselves so that a new role gets
// its row (ownerKeyedSteps), (b1) acceptance with no key, (b2) acceptance with another key, (c) no
// step implementer, (d) a review step before any implementer and (f) an acceptance with no step
// before it. A project's default_steps names no role a plan defines.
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
