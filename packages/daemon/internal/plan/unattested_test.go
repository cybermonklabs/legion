package plan

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
)

// unattestedReason is Validate's reason for task, whose last step of the type implementation is
// role at step at and whose work no step attests.
func unattestedReason(task, role string, at int) string {
	return fmt.Sprintf("task %s has no step that attests its work (R24): add a tester or reviewer step after its last step of the type implementation, "+
		"%s at step %d, or a task that needs %s with a tester or reviewer step and no step of the type implementation.", task, role, at, task)
}

// Each implementation task has at least one step that attests its work, and Validate refuses each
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
// unattestedReasons removed from Validate, under which no row gets the refusal of a task that no
// step attests.
func TestValidateRefusesAnImplementationTaskThatNoStepAttests(t *testing.T) {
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
			{Task: "a", Reason: "step 2 of task a names the role prober, which neither the deployment nor the plan defines."},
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
			plan: needing(needing(tasks("a", "implementer", "c", "tester", "d", "reviewer"), "c", "d"), "d", "c", "a"),
			want: []Refusal{{Task: "c", Reason: "task c needs itself: c needs d, d needs c."}}},
		{name: "a task that names no steps", plan: Plan{Tasks: []Task{{ID: "a"}}}},
		{name: "a task of a sub-owner", plan: Plan{Tasks: []Task{{ID: "f", Owner: "architect"}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := Validate(tc.plan, d); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("Validate =\n%+v\nwant\n%+v", got, tc.want)
			}
		})
	}
}

// Legion's own default steps, which a task that names no steps runs where the project sets none
// (DefaultStepWords), attest the implementer's work with the tester and the reviewer after it, so
// config's checkDefaultSteps, which judges a project's default steps as the plan of one task with
// them (Refusals), takes them, and a task that names no steps is attested wherever no project
// names others. The control is the same line with its tester and its reviewer taken out, which
// the check refuses.
func TestLegionsDefaultStepsAttestTheImplementersWork(t *testing.T) {
	t.Parallel()
	defaults := Plan{Tasks: []Task{{ID: DefaultTask, Steps: DefaultSteps()}}}
	if got := Refusals(defaults, builtin); len(got) != 0 {
		t.Fatalf("Refusals(%s) = %+v, want none", strings.Join(DefaultStepWords, " "), got)
	}
	control := oneTask(DefaultTask, "planner implementer acceptance:owner")
	if got, want := Refusals(control, builtin), []Refusal{{Task: DefaultTask, Reason: unattestedReason(DefaultTask, "implementer", 2)}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("Refusals(planner implementer acceptance:owner) = %+v, want %+v", got, want)
	}
}

// A deployment whose projects set `default_steps: [implementer, reviewer]` runs a reviewer after
// the implementer, which attests its work, so checkDefaultSteps takes those steps. The control is
// the implementer alone, which it refuses.
func TestAnImplementerAndAReviewerAsDefaultStepsAttestTheImplementersWork(t *testing.T) {
	t.Parallel()
	if got := Refusals(oneTask(DefaultTask, "implementer reviewer"), builtin); len(got) != 0 {
		t.Fatalf("Refusals(implementer reviewer) = %+v, want none", got)
	}
	if got, want := Refusals(oneTask(DefaultTask, "implementer"), builtin), []Refusal{{Task: DefaultTask, Reason: unattestedReason(DefaultTask, "implementer", 1)}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("Refusals(implementer) = %+v, want %+v", got, want)
	}
}
