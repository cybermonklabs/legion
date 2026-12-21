package plan

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// unattestedReason is Unattested's reason for task, whose last step of the type implementation is
// role at step at and whose work no step attests.
func unattestedReason(task, role string, at int) string {
	return fmt.Sprintf("task %s has no step that attests its work: add a tester or reviewer step after its last step of the type implementation, "+
		"%s at step %d, or a task that needs %s with a tester or reviewer step and no step of the type implementation.", task, role, at, task)
}

// Each implementation task has at least one step that attests its work, and Unattested names each
// task that has none, naming it, its last step of the type implementation and how to attest it. A
// step attests where the engine has it attest (record.AttestingStep, AttestedInputs and
// ImplementationInputs): a step of the type testing or review, but acceptance and a step of the
// key owner, after its task's last step of the type implementation; or such a step of a task with
// no step of that type that needs the task, directly or through tasks with none. A tester that
// shares the implementer's key is taken: the engine runs it on its own claim, so the rule that a
// fresh agent attests holds there. A task that names no steps runs the project's default steps,
// which the configuration loader holds to this check, and a task of a sub-owner runs none.
//
// The faults are a check that takes a step before the implementer, the owner's acceptance, a
// role with no type, a needer that implements, a task that runs the default steps or a need of no
// task of the plan as an attestation, and one that misses an attesting task whose needs reach the
// implementation task through a task with none, a task of a sub-owner among them, or past a need
// of no task of the plan, or whose search never ends on a cycle of needs. The control is
// unattestedTasks answering none, under which no row gets the reason of a task that no step
// attests.
func TestUnattestedNamesAnImplementationTaskThatNoStepAttests(t *testing.T) {
	t.Parallel()
	d := withRole("checker", TypeTesting)
	d.Roles["critic"] = RoleDef{Name: "critic", Type: TypeReview}
	d.Roles["coder"] = RoleDef{Name: "coder", Type: TypeImplementation}
	refused := func(task, role string, at int) Refusal {
		return Refusal{Task: task, Reason: unattestedReason(task, role, at)}
	}
	// tasks is the plan of one task for each pair of words it is given: the task's id, then its steps.
	tasks := func(idsAndSteps ...string) Plan {
		if len(idsAndSteps)%2 != 0 {
			t.Fatalf("tasks(%q): each task takes two words, its id and its steps", idsAndSteps)
		}
		var p Plan
		for i := 0; i < len(idsAndSteps); i += 2 {
			p.Tasks = append(p.Tasks, oneTask(idsAndSteps[i], idsAndSteps[i+1]).Tasks[0])
		}
		return p
	}
	// needing is p with task needing needs; p must hold task.
	needing := func(p Plan, task string, needs ...string) Plan {
		for i := range p.Tasks {
			if p.Tasks[i].ID == task {
				p.Tasks[i].Needs = needs
				return p
			}
		}
		t.Fatalf("needing(%s, %q): the plan holds no task %s", task, needs, task)
		return p
	}
	withRoleBlock := func(p Plan, role PlanRole) Plan {
		p.Roles = append(p.Roles, role)
		return p
	}
	for _, tc := range []struct {
		name string
		plan Plan
		want []Refusal
	}{
		{name: "a lone implementer", plan: oneTask("a", "implementer"), want: []Refusal{refused("a", "implementer", 1)}},
		{name: "the owner's acceptance after the implementer", plan: oneTask("a", "implementer acceptance:owner"),
			want: []Refusal{refused("a", "implementer", 1)}},
		{name: "a planner after the implementer", plan: oneTask("a", "implementer planner"), want: []Refusal{refused("a", "implementer", 1)}},
		{name: "a tester before the implementer", plan: oneTask("a", "tester implementer"), want: []Refusal{refused("a", "implementer", 2)}},
		{name: "a role of the deployment of the type review before the implementer", plan: oneTask("a", "critic implementer"),
			want: []Refusal{refused("a", "implementer", 2)}},
		{name: "a role of the type testing of the key owner", plan: oneTask("a", "implementer checker:owner"),
			want: []Refusal{refused("a", "implementer", 1)}},
		{name: "a role nobody defines after the implementer", plan: oneTask("a", "implementer prober"), want: []Refusal{
			refused("a", "implementer", 1)}},
		{name: "a role of the plan with no type after the implementer", plan: withRoleBlock(oneTask("a", "implementer prober"), PlanRole{Name: "prober"}),
			want: []Refusal{refused("a", "implementer", 1)}},
		{name: "a step of the type implementation after the tester", plan: oneTask("a", "implementer tester coder"),
			want: []Refusal{refused("a", "coder", 3)}},
		{name: "a needer that implements", plan: needing(tasks("a", "implementer", "b", "implementer tester"), "b", "a"),
			want: []Refusal{refused("a", "implementer", 1)}},
		{name: "a needer whose one step is the owner's acceptance", plan: needing(tasks("a", "implementer", "c", "acceptance:owner"), "c", "a"),
			want: []Refusal{refused("a", "implementer", 1)}},
		{name: "a needer that runs the default steps", plan: needing(Plan{Tasks: []Task{oneTask("a", "implementer").Tasks[0], {ID: "b"}}}, "b", "a"),
			want: []Refusal{refused("a", "implementer", 1)}},
		{name: "an attesting task whose needs reach the task through a task that implements",
			plan: needing(needing(tasks("a", "implementer", "b", "implementer reviewer", "c", "tester"), "b", "a"), "c", "b"),
			want: []Refusal{refused("a", "implementer", 1)}},
		// A task that names no steps runs the default steps, which implement: the engine's
		// ImplementationInputs stops at it, so c's tester attests b alone.
		{name: "an attesting task whose needs reach the task through a task that runs the default steps",
			plan: needing(needing(Plan{Tasks: []Task{oneTask("a", "implementer").Tasks[0], {ID: "b"}, oneTask("c", "tester").Tasks[0]}}, "b", "a"), "c", "b"),
			want: []Refusal{refused("a", "implementer", 1)}},
		// A need of no task of the plan names no task: it attests none, the first task of the plan
		// among them.
		{name: "an attesting task whose one need names no task of the plan", plan: needing(tasks("a", "implementer", "c", "tester"), "c", "x"),
			want: []Refusal{refused("a", "implementer", 1)}},
		{name: "each task no step attests, in task order", plan: tasks("b", "implementer", "a", "coder implementer"),
			want: []Refusal{refused("b", "implementer", 1), refused("a", "implementer", 2)}},
		{name: "a tester after the implementer", plan: oneTask("a", "implementer tester")},
		{name: "a reviewer after the implementer", plan: oneTask("a", "implementer reviewer")},
		{name: "a reviewer after a planner and the implementer", plan: oneTask("a", "planner implementer reviewer acceptance:owner")},
		{name: "a role of the deployment of the type testing after the implementer", plan: oneTask("a", "implementer checker")},
		{name: "a role of the deployment of the type review after the implementer", plan: oneTask("a", "implementer critic")},
		{name: "a role of the plan of the type review after the implementer",
			plan: withRoleBlock(oneTask("a", "implementer auditor"), PlanRole{Name: "auditor", Type: TypeReview})},
		{name: "a tester that shares the implementer's key", plan: oneTask("a", "implementer:k tester:k")},
		{name: "a join of the tester and the reviewer after the implementer", plan: oneTask("a", "implementer tester+reviewer")},
		{name: "an integration task's tester", plan: needing(tasks("a", "implementer", "c", "tester"), "c", "a")},
		{name: "an integration task's reviewer through a task that implements nothing",
			plan: needing(needing(tasks("a", "implementer", "m", "acceptance:owner", "c", "reviewer"), "m", "a"), "c", "m")},
		// A task of a sub-owner names no steps and so implements nothing: the search reads through it
		// as the engine's ImplementationInputs reads through a task with no step of that type.
		{name: "an integration task's reviewer through a task of a sub-owner",
			plan: needing(needing(Plan{Tasks: []Task{oneTask("a", "implementer").Tasks[0], {ID: "f", Owner: "architect"}, oneTask("c", "reviewer").Tasks[0]}}, "f", "a"), "c", "f")},
		// A need of no task of the plan attests nothing and ends no search: c's next need is a.
		{name: "an integration task's tester that needs a task the plan does not hold before the task",
			plan: needing(tasks("a", "implementer", "c", "tester"), "c", "x", "a")},
		// The search ends on a cycle of needs, which Validate refuses as such, and d's need of a
		// attests a.
		{name: "integration tasks that need each other, one of which needs the task",
			plan: needing(needing(tasks("a", "implementer", "c", "tester", "d", "reviewer"), "c", "d"), "d", "c", "a")},
		{name: "a task that names no steps", plan: Plan{Tasks: []Task{{ID: "a"}}}},
		{name: "a task of a sub-owner", plan: Plan{Tasks: []Task{{ID: "f", Owner: "architect"}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := Unattested(tc.plan, d); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("Unattested =\n%+v\nwant\n%+v", got, tc.want)
			}
		})
	}
}

// Legion's own default steps, which a task that names no steps runs where the project sets none
// (DefaultStepWords), attest the implementer's work with the tester and the reviewer after it, so
// config's checkDefaultSteps, which judges a project's default steps as the plan of one task with
// them (Refusals, Unattested), takes them with no warning, and a task that
// names no steps is attested wherever no project names others. The control is the same line with
// its tester and its reviewer taken out, which is taken and warned of.
func TestLegionsDefaultStepsAttestTheImplementersWork(t *testing.T) {
	t.Parallel()
	defaults := Plan{Tasks: []Task{{ID: DefaultTask, Steps: DefaultSteps()}}}
	if got := slices.Concat(Refusals(defaults, builtin), Unattested(defaults, builtin)); len(got) != 0 {
		t.Fatalf("Refusals and Unattested of %s = %+v, want none", strings.Join(DefaultStepWords, " "), got)
	}
	control := oneTask(DefaultTask, "planner implementer acceptance:owner")
	if got := Refusals(control, builtin); len(got) != 0 {
		t.Fatalf("Refusals(planner implementer acceptance:owner) = %+v, want none", got)
	}
	if got, want := Unattested(control, builtin), []Refusal{{Task: DefaultTask, Reason: unattestedReason(DefaultTask, "implementer", 2)}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("Unattested(planner implementer acceptance:owner) = %+v, want %+v", got, want)
	}
}

// A deployment whose projects set `default_steps: [implementer, reviewer]` runs a reviewer after
// the implementer, which attests its work, so the loader takes those steps with no warning. The
// control is the implementer alone, which it takes and warns of.
func TestAnImplementerAndAReviewerAsDefaultStepsAttestTheImplementersWork(t *testing.T) {
	t.Parallel()
	if got := slices.Concat(Refusals(oneTask(DefaultTask, "implementer reviewer"), builtin), Unattested(oneTask(DefaultTask, "implementer reviewer"), builtin)); len(got) != 0 {
		t.Fatalf("Refusals and Unattested of implementer reviewer = %+v, want none", got)
	}
	if got := Refusals(oneTask(DefaultTask, "implementer"), builtin); len(got) != 0 {
		t.Fatalf("Refusals(implementer) = %+v, want none", got)
	}
	if got, want := Unattested(oneTask(DefaultTask, "implementer"), builtin), []Refusal{{Task: DefaultTask, Reason: unattestedReason(DefaultTask, "implementer", 1)}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("Unattested(implementer) = %+v, want %+v", got, want)
	}
}

// The workflow judges a later version against the plan in force (UnattestedSince): it refuses a task
// no step attests where it is new or newly so, and warns of one the plan in force holds unchanged:
// a task the version does not change (ChangedTasks: the same steps word for word, the same text,
// needs and merges, and the same block of each role its steps name), with no step attesting it in
// the plan in force either. So a give again of the version in force, and a later version that
// leaves such a task as it was, warn of it; a later version that adds one, changes its steps, only
// its text or only its needs, takes off its own tester, or deletes the task whose tester attested
// it, refuses it. The faults are a split that warns of a task by its id alone, one that compares
// the steps and not the text, one that compares the steps and text and not the rest of the block,
// one that reads attestation in the given plan only, and one that refuses every such task; the
// controls are the warned rows, which the last fault refuses, and the rows of a changed task or a
// removed attester, which the first four warn of.
func TestUnattestedSinceRefusesANewTaskNoStepAttestsAndWarnsOfOneInForce(t *testing.T) {
	t.Parallel()
	plans := func(idsAndSteps ...string) Plan {
		var p Plan
		for i := 0; i+1 < len(idsAndSteps); i += 2 {
			p.Tasks = append(p.Tasks, oneTask(idsAndSteps[i], idsAndSteps[i+1]).Tasks[0])
		}
		return p
	}
	needing := func(p Plan, task string, needs ...string) Plan {
		for i := range p.Tasks {
			if p.Tasks[i].ID == task {
				p.Tasks[i].Needs = needs
			}
		}
		return p
	}
	withRoles := func(p Plan, roles ...PlanRole) Plan {
		p.Roles = roles
		return p
	}
	retexted := func(p Plan, task, text string) Plan {
		for i := range p.Tasks {
			if p.Tasks[i].ID == task {
				p.Tasks[i].Text = text
			}
		}
		return p
	}
	named := func(task, role string, at int) Refusal {
		return Refusal{Task: task, Reason: unattestedReason(task, role, at)}
	}
	for _, tc := range []struct {
		name            string
		given, inForce  Plan
		refused, warned []Refusal
	}{
		{name: "a give again of the version in force", given: plans("a", "implementer"), inForce: plans("a", "implementer"),
			warned: []Refusal{named("a", "implementer", 1)}},
		{name: "a later version that leaves the task as it was and adds one that is attested",
			given:   needing(plans("a", "implementer", "b", "implementer reviewer"), "b", "a"),
			inForce: plans("a", "implementer"), warned: []Refusal{named("a", "implementer", 1)}},
		{name: "a later version that adds a task no step attests",
			given:   needing(plans("a", "implementer", "b", "implementer"), "b", "a"),
			inForce: plans("a", "implementer"), refused: []Refusal{named("b", "implementer", 1)}, warned: []Refusal{named("a", "implementer", 1)}},
		// The rest of the block is compared too: a version that gives the task only a new need
		// changes the task.
		{name: "a later version that changes only the task's needs",
			given:   needing(plans("a", "implementer", "b", "implementer reviewer"), "a", "b"),
			inForce: plans("a", "implementer", "b", "implementer reviewer"), refused: []Refusal{named("a", "implementer", 1)}},
		{name: "a later version that changes the steps of the task", given: plans("a", "implementer planner"),
			inForce: plans("a", "implementer"), refused: []Refusal{named("a", "implementer", 1)}},
		{name: "a later version that takes off the task's tester", given: plans("a", "implementer"),
			inForce: plans("a", "implementer tester"), refused: []Refusal{named("a", "implementer", 1)}},
		{name: "a later version that deletes the task whose tester attested the task", given: plans("a", "implementer"),
			inForce: needing(plans("a", "implementer", "c", "tester"), "c", "a"), refused: []Refusal{named("a", "implementer", 1)}},
		// Each plan is judged with its own role blocks: the auditor attested a in the plan in
		// force, where its block gave it the type review, and attests nothing in the version
		// given, whose block gives it no type.
		{name: "a later version whose role block takes the type off the task's auditor",
			given:   withRoles(plans("a", "implementer auditor"), PlanRole{Name: "auditor"}),
			inForce: withRoles(plans("a", "implementer auditor"), PlanRole{Name: "auditor", Type: TypeReview}), refused: []Refusal{named("a", "implementer", 1)}},
		// The steps are compared word for word, keys among them.
		{name: "a later version that gives the task's implementer a key", given: plans("a", "implementer:k"),
			inForce: plans("a", "implementer"), refused: []Refusal{named("a", "implementer", 1)}},
		// The text is compared too: a version that changes only the task's text changes the task.
		{name: "a later version that changes only the task's text", given: retexted(plans("a", "implementer"), "a", "Build the widget again."),
			inForce: plans("a", "implementer"), refused: []Refusal{named("a", "implementer", 1)}},
		// The plan in force of the default steps: a task that names no steps runs them, and is no
		// task a later version leaves as it was.
		{name: "a later version over the default steps", given: plans("a", "implementer"),
			inForce: Plan{Tasks: []Task{{ID: DefaultTask}}}, refused: []Refusal{named("a", "implementer", 1)}},
		{name: "a later version that attests the task", given: plans("a", "implementer reviewer"), inForce: plans("a", "implementer")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			refused, warned := UnattestedSince(tc.given, tc.inForce, builtin)
			if !reflect.DeepEqual(refused, tc.refused) || !reflect.DeepEqual(warned, tc.warned) {
				t.Fatalf("UnattestedSince refused %+v and warned %+v, want refused %+v and warned %+v", refused, warned, tc.refused, tc.warned)
			}
		})
	}
}

// The engine reads a step's type as it was stored when the step was given (record.AttestingStep),
// and UnattestedSince reads the roles in force now (RolesOf), so a deployment that gives a role
// another type between two versions makes them disagree on which task is attested. UnattestedSince
// judges the plan in force and the version given with the same roles, so a task the version leaves
// as it was is never refused under any type: it is warned of where the type now attests nothing,
// and named by neither list where it attests. The fault is a split that judges the plan in force
// with types of its own; the control is the same task with another step, refused under each type
// that attests nothing.
func TestUnattestedSinceRefusesNoTaskAVersionLeavesAsItWasWhateverTheRoleIsTypedNow(t *testing.T) {
	t.Parallel()
	steps := func(words string) Plan { return oneTask("a", words) }
	for _, typ := range []Type{TypeTesting, TypeReview, TypeImplementation, "fuzzing", ""} {
		t.Run("checker of the type "+cmpOr(string(typ), "none"), func(t *testing.T) {
			d := withRole("checker", typ)
			held := steps("implementer checker")
			refused, warned := UnattestedSince(steps("implementer checker"), held, d)
			attests := typ == TypeTesting || typ == TypeReview
			if len(refused) != 0 || (len(warned) == 0) != attests {
				t.Fatalf("UnattestedSince of a task left as it was refused %+v and warned %+v, want none refused and a warning only where checker attests nothing", refused, warned)
			}
			if refused, _ := UnattestedSince(steps("implementer checker planner"), held, d); attests == (len(refused) != 0) {
				t.Fatalf("UnattestedSince of a task whose steps changed refused %+v, want a refusal only where checker attests nothing", refused)
			}
		})
	}
}

func TestUnattestedIgnoresAnExplicitTargetTheAttesterDoesNotNeed(t *testing.T) {
	t.Parallel()
	integration := oneTask("integration", "tester").Tasks[0]
	integration.Needs = []string{"a"}
	integration.Attests = []string{"b"}
	p := Plan{Tasks: []Task{
		oneTask("a", "implementer reviewer").Tasks[0],
		oneTask("b", "implementer").Tasks[0],
		integration,
	}}
	unneeded := Refusal{Task: "integration", Reason: "task integration lists task b in attests but does not need it."}
	if got := Validate(p, builtin); !slices.Contains(got, unneeded) {
		t.Errorf("Validate = %+v, want refusal %+v", got, unneeded)
	}
	if got, want := Unattested(p, builtin), []Refusal{{Task: "b", Reason: unattestedReason("b", "implementer", 1)}}; !slices.Equal(got, want) {
		t.Errorf("Unattested with b outside needs = %+v, want %+v", got, want)
	}

	p.Tasks[2].Needs = []string{"a", "b"}
	if got := Unattested(p, builtin); len(got) != 0 {
		t.Errorf("Unattested with b in needs = %+v, want none", got)
	}
}

func TestAttestationRefusalsCheckOnlySelectedTasks(t *testing.T) {
	t.Parallel()
	effective := map[string][]AttestationStep{
		"a":           {{Step: Step{Role: "implementer"}, Type: TypeImplementation}},
		"b":           {{Step: Step{Role: "implementer", Key: "shared"}, Type: TypeImplementation}},
		"integration": {{Step: Step{Role: "tester", Key: "shared"}, Type: TypeTesting}},
	}
	for _, tc := range []struct {
		name    string
		attests []string
		refused bool
	}{
		{name: "does not attest b", attests: []string{"a"}},
		{name: "explicitly attests b", attests: []string{"b"}, refused: true},
		{name: "default attests both", refused: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tasks := []Task{{ID: "a"}, {ID: "b"}, {ID: "integration", Needs: []string{"a", "b"}, Attests: tc.attests}}
			refusals := AttestationRefusals(tasks, effective, AttestationStanding{Done: map[string]bool{"b": true}})
			if !tc.refused {
				if len(refusals) != 0 {
					t.Errorf("the unselected task b caused a refusal: %+v", refusals)
				}
				return
			}
			for _, cause := range []string{"same key", "which is done"} {
				if !slices.ContainsFunc(refusals, func(refusal Refusal) bool {
					return refusal.Task == "integration" && strings.Contains(refusal.Reason, "task b") && strings.Contains(refusal.Reason, cause)
				}) {
					t.Errorf("missing refusal of integration's attestation of b for %q: %+v", cause, refusals)
				}
			}
		})
	}
}

func TestAttestationRefusalsCompareStoredAndNewSelectionsForDoneWork(t *testing.T) {
	t.Parallel()
	tasks := func(target string) []Task {
		return []Task{{ID: "a"}, {ID: "b"}, {ID: "integration", Needs: []string{"a", "b"}, Attests: []string{target}}}
	}
	steps := map[string][]AttestationStep{
		"a":           {{Step: Step{Role: "implementer"}, Type: TypeImplementation}},
		"b":           {{Step: Step{Role: "implementer"}, Type: TypeImplementation}},
		"integration": {{Step: Step{Role: "tester"}, Type: TypeTesting}},
	}
	held := AttestationStanding{Tasks: tasks("a"), Steps: steps, Done: map[string]bool{"b": true}}
	if got := AttestationRefusals(tasks("b"), steps, held); len(got) != 1 ||
		got[0].Task != "integration" || !strings.Contains(got[0].Reason, "newly attests task b, which is done") {
		t.Errorf("newly attesting done work: got %+v, want refusal of task b", got)
	}
	held.Tasks = tasks("b")
	if got := AttestationRefusals(tasks("b"), steps, held); len(got) != 0 {
		t.Errorf("already attesting done work: got %+v, want no refusal", got)
	}
}

func TestAttestationRefusalsKeepDefaultTraversalThroughAnExplicitAttester(t *testing.T) {
	t.Parallel()
	tasks := []Task{
		{ID: "a"}, {ID: "b"},
		{ID: "inner", Needs: []string{"a", "b"}, Attests: []string{"a"}},
		{ID: "outer", Needs: []string{"inner"}},
	}
	steps := map[string][]AttestationStep{
		"a":     {{Step: Step{Role: "implementer"}, Type: TypeImplementation}},
		"b":     {{Step: Step{Role: "implementer", Key: "shared"}, Type: TypeImplementation}},
		"inner": {{Step: Step{Role: "tester", Key: "shared"}, Type: TypeTesting}},
		"outer": {{Step: Step{Role: "tester", Key: "shared"}, Type: TypeTesting}},
	}
	got := AttestationRefusals(tasks, steps, AttestationStanding{})
	if len(got) != 1 || got[0].Task != "outer" || !strings.Contains(got[0].Reason, "attests task b and uses the same key") {
		t.Errorf("only the outer attester should attest b and conflict with its key, got %+v", got)
	}
}

// cmpOr is s, or or where s is empty.
func cmpOr(s, or string) string {
	if s == "" {
		return or
	}
	return s
}
