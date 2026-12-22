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
			_, changes := CompareTasks(tc.inForce, tc.given, nil)
			refused, warned := UnattestedSince(tc.given, tc.inForce, builtin, nil, nil, changes)
			if !reflect.DeepEqual(refused, tc.refused) || !reflect.DeepEqual(warned, tc.warned) {
				t.Fatalf("UnattestedSince refused %+v and warned %+v, want refused %+v and warned %+v", refused, warned, tc.refused, tc.warned)
			}
		})
	}
}

func TestUnattestedSinceRefusesAReplacementOfAnUnattestedTask(t *testing.T) {
	t.Parallel()
	held := oneTask("a", "implementer")
	held.Version, held.Tasks[0].BlockID = 1, "a@1"
	given := oneTask("a", "implementer")
	given.Version, given.Tasks[0].BlockID = 2, "a@2"
	for _, keep := range []bool{false, true} {
		next, changes := CompareTasks(held, given, func(string) bool { return keep })
		refused, warned := UnattestedSince(next, held, builtin, nil, nil, changes)
		if keep && (len(refused) != 0 || len(warned) != 1) ||
			!keep && (len(refused) != 1 || len(warned) != 0) {
			t.Fatalf("keep held task = %t: refused %+v, warned %+v", keep, refused, warned)
		}
	}
}

// The engine judges a step's attestation at the type stored with the step (record.AttestingStep),
// and a deployment can give a role another type after a step of it is stored. UnattestedSince
// judges each step at the type the workflow runs it at: the plan in force at its stored types
// (held), the steps the version keeps at theirs (kept), and only the steps it writes at the type
// the roles give now. So a task the version leaves as it was is never refused: it is warned of
// where its stored checker attests nothing, whatever checker's type is now; and a task whose steps
// the version changes is written anew, and refused where checker's type now attests nothing. A
// task b the version keeps, whose stored checker step of the type planning reads a, attests nothing
// even where checker is of the type review now, so a version that takes a's reviewer off refuses
// a. The faults are a split that judges every step at the roles' types, and one that reads the
// stored types of the plan in force alone; the controls are each case at the other type, and b
// stored at the type review, which attests a.
func TestUnattestedSinceJudgesEachStepAtTheTypeTheWorkflowRunsItAt(t *testing.T) {
	t.Parallel()
	attests := func(typ Type) bool { return typ == TypeTesting || typ == TypeReview }
	types := []Type{TypeTesting, TypeReview, TypeImplementation, TypePlanning, "fuzzing", ""}
	for _, stored := range types {
		for _, now := range types {
			t.Run(fmt.Sprintf("checker stored at %s, of the type %s now", cmpOr(string(stored), "none"), cmpOr(string(now), "none")), func(t *testing.T) {
				d := withRole("checker", now)
				held := StepTypes{"a": {TypeImplementation, stored}}
				inForce := oneTask("a", "implementer checker")
				_, unchanged := CompareTasks(inForce, inForce, nil)
				refused, warned := UnattestedSince(inForce, inForce, d, held, held, unchanged)
				if len(refused) != 0 || (len(warned) == 0) != attests(stored) {
					t.Fatalf("UnattestedSince of a task left as it was refused %+v and warned %+v, want none refused and a warning only where its stored checker attests nothing", refused, warned)
				}
				given := oneTask("a", "implementer checker planner")
				_, changed := CompareTasks(inForce, given, nil)
				if refused, _ := UnattestedSince(given, inForce, d, held, nil, changed); attests(now) == (len(refused) != 0) {
					t.Fatalf("UnattestedSince of a task whose steps changed refused %+v, want a refusal only where checker attests nothing now", refused)
				}
			})
		}
	}
	d := withRole("checker", TypeReview)
	both := func(aSteps string) Plan {
		p := Plan{Tasks: []Task{oneTask("a", aSteps).Tasks[0], oneTask("b", "checker").Tasks[0]}}
		p.Tasks[1].Needs = []string{"a"}
		return p
	}
	inForce, given := both("implementer reviewer"), both("implementer")
	_, changes := CompareTasks(inForce, given, nil)
	for _, bType := range []Type{TypePlanning, TypeReview} {
		held := StepTypes{"a": {TypeImplementation, TypeReview}, "b": {bType}}
		refused, warned := UnattestedSince(given, inForce, d, held, StepTypes{"b": held["b"]}, changes)
		var want []Refusal
		if !attests(bType) {
			want = []Refusal{{Task: "a", Reason: unattestedReason("a", "implementer", 1)}}
		}
		if !reflect.DeepEqual(refused, want) || len(warned) != 0 {
			t.Fatalf("UnattestedSince of a version that takes a's reviewer off, b kept at the type %s, refused %+v and warned %+v, want refused %+v", bType, refused, warned, want)
		}
	}
}

// cmpOr is s, or or where s is empty.
func cmpOr(s, or string) string {
	if s == "" {
		return or
	}
	return s
}
