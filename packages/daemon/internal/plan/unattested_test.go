package plan

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func unattestedReason(task, role string, at int) string {
	return fmt.Sprintf("task %s has no step that attests its work: add a tester or reviewer step after its last step of the type implementation, "+
		"%s at step %d, or a task that needs %s with a tester or reviewer step and no step of the type implementation.", task, role, at, task)
}

func TestUnattestedNamesAnImplementationTaskThatNoStepAttests(t *testing.T) {
	t.Parallel()
	withCheckers := func(p Plan) Plan {
		return definingRole(definingRole(definingRole(p, "checker", TypeTesting), "critic", TypeReview), "coder", TypeImplementation)
	}
	refused := func(task, role string, at int) Refusal {
		return Refusal{Task: task, Reason: unattestedReason(task, role, at)}
	}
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
		{name: "a role the plan defines of the type review before the implementer", plan: oneTask("a", "critic implementer"),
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
		{name: "an attesting task whose needs reach the task through a task that runs the default steps",
			plan: needing(needing(Plan{Tasks: []Task{oneTask("a", "implementer").Tasks[0], {ID: "b"}, oneTask("c", "tester").Tasks[0]}}, "b", "a"), "c", "b"),
			want: []Refusal{refused("a", "implementer", 1)}},
		{name: "an attesting task whose one need names no task of the plan", plan: needing(tasks("a", "implementer", "c", "tester"), "c", "x"),
			want: []Refusal{refused("a", "implementer", 1)}},
		{name: "each task no step attests, in task order", plan: tasks("b", "implementer", "a", "coder implementer"),
			want: []Refusal{refused("b", "implementer", 1), refused("a", "implementer", 2)}},
		{name: "a tester after the implementer", plan: oneTask("a", "implementer tester")},
		{name: "a reviewer after the implementer", plan: oneTask("a", "implementer reviewer")},
		{name: "a reviewer after a planner and the implementer", plan: oneTask("a", "planner implementer reviewer acceptance:owner")},
		{name: "a role the plan defines of the type testing after the implementer", plan: oneTask("a", "implementer checker")},
		{name: "a role the plan defines of the type review after the implementer", plan: oneTask("a", "implementer critic")},
		{name: "a role of the plan of the type review after the implementer",
			plan: withRoleBlock(oneTask("a", "implementer auditor"), PlanRole{Name: "auditor", Type: TypeReview})},
		{name: "a tester that shares the implementer's key", plan: oneTask("a", "implementer:k tester:k")},
		{name: "a join of the tester and the reviewer after the implementer", plan: oneTask("a", "implementer tester+reviewer")},
		{name: "an integration task's tester", plan: needing(tasks("a", "implementer", "c", "tester"), "c", "a")},
		{name: "an integration task's reviewer through a task that implements nothing",
			plan: needing(needing(tasks("a", "implementer", "m", "acceptance:owner", "c", "reviewer"), "m", "a"), "c", "m")},
		{name: "an integration task's reviewer through a task of a sub-owner",
			plan: needing(needing(Plan{Tasks: []Task{oneTask("a", "implementer").Tasks[0], {ID: "f", Owner: "architect"}, oneTask("c", "reviewer").Tasks[0]}}, "f", "a"), "c", "f")},
		{name: "an integration task's tester that needs a task the plan does not hold before the task",
			plan: needing(tasks("a", "implementer", "c", "tester"), "c", "x", "a")},
		{name: "integration tasks that need each other, one of which needs the task",
			plan: needing(needing(tasks("a", "implementer", "c", "tester", "d", "reviewer"), "c", "d"), "d", "c", "a")},
		{name: "a task that names no steps", plan: Plan{Tasks: []Task{{ID: "a"}}}},
		{name: "a task of a sub-owner", plan: Plan{Tasks: []Task{{ID: "f", Owner: "architect"}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := Unattested(withCheckers(tc.plan), builtin); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("Unattested =\n%+v\nwant\n%+v", got, tc.want)
			}
		})
	}
}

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
		{name: "a later version that changes only the task's needs",
			given:   needing(plans("a", "implementer", "b", "implementer reviewer"), "a", "b"),
			inForce: plans("a", "implementer", "b", "implementer reviewer"), refused: []Refusal{named("a", "implementer", 1)}},
		{name: "a later version that changes the steps of the task", given: plans("a", "implementer planner"),
			inForce: plans("a", "implementer"), refused: []Refusal{named("a", "implementer", 1)}},
		{name: "a later version that takes off the task's tester", given: plans("a", "implementer"),
			inForce: plans("a", "implementer tester"), refused: []Refusal{named("a", "implementer", 1)}},
		{name: "a later version that deletes the task whose tester attested the task", given: plans("a", "implementer"),
			inForce: needing(plans("a", "implementer", "c", "tester"), "c", "a"), refused: []Refusal{named("a", "implementer", 1)}},
		{name: "a later version whose role block takes the type off the task's auditor",
			given:   withRoles(plans("a", "implementer auditor"), PlanRole{Name: "auditor"}),
			inForce: withRoles(plans("a", "implementer auditor"), PlanRole{Name: "auditor", Type: TypeReview}), refused: []Refusal{named("a", "implementer", 1)}},
		{name: "a later version that gives the task's implementer a key", given: plans("a", "implementer:k"),
			inForce: plans("a", "implementer"), refused: []Refusal{named("a", "implementer", 1)}},
		{name: "a later version that changes only the task's text", given: retexted(plans("a", "implementer"), "a", "Build the widget again."),
			inForce: plans("a", "implementer"), refused: []Refusal{named("a", "implementer", 1)}},
		{name: "a later version over the default steps", given: plans("a", "implementer"),
			inForce: Plan{Tasks: []Task{{ID: DefaultTask}}}, refused: []Refusal{named("a", "implementer", 1)}},
		{name: "a later version that attests the task", given: plans("a", "implementer reviewer"), inForce: plans("a", "implementer")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			refused, warned := UnattestedSince(tc.given, tc.inForce, builtin, nil, nil)
			if !reflect.DeepEqual(refused, tc.refused) || !reflect.DeepEqual(warned, tc.warned) {
				t.Fatalf("UnattestedSince refused %+v and warned %+v, want refused %+v and warned %+v", refused, warned, tc.refused, tc.warned)
			}
		})
	}
}

func TestUnattestedSinceJudgesEachStepAtTheTypeTheWorkflowRunsItAt(t *testing.T) {
	t.Parallel()
	attests := func(typ Type) bool { return typ == TypeTesting || typ == TypeReview }
	types := []Type{TypeTesting, TypeReview, TypeImplementation, TypePlanning, "fuzzing", ""}
	for _, stored := range types {
		for _, now := range types {
			t.Run(fmt.Sprintf("checker stored at %s, of the type %s now", cmpOr(string(stored), "none"), cmpOr(string(now), "none")), func(t *testing.T) {
				checker := func(steps string) Plan { return definingRole(oneTask("a", steps), "checker", now) }
				held := StepTypes{"a": {TypeImplementation, stored}}
				inForce := checker("implementer checker")
				refused, warned := UnattestedSince(checker("implementer checker"), inForce, builtin, held, held)
				if len(refused) != 0 || (len(warned) == 0) != attests(stored) {
					t.Fatalf("UnattestedSince of a task left as it was refused %+v and warned %+v, want none refused and a warning only where its stored checker attests nothing", refused, warned)
				}
				if refused, _ := UnattestedSince(checker("implementer checker planner"), inForce, builtin, held, nil); attests(now) == (len(refused) != 0) {
					t.Fatalf("UnattestedSince of a task whose steps changed refused %+v, want a refusal only where checker attests nothing now", refused)
				}
			})
		}
	}
	both := func(aSteps string) Plan {
		p := Plan{Tasks: []Task{oneTask("a", aSteps).Tasks[0], oneTask("b", "checker").Tasks[0]}}
		p.Tasks[1].Needs = []string{"a"}
		return definingRole(p, "checker", TypeReview)
	}
	inForce, given := both("implementer reviewer"), both("implementer")
	for _, bType := range []Type{TypePlanning, TypeReview} {
		held := StepTypes{"a": {TypeImplementation, TypeReview}, "b": {bType}}
		refused, warned := UnattestedSince(given, inForce, builtin, held, StepTypes{"b": held["b"]})
		var want []Refusal
		if !attests(bType) {
			want = []Refusal{{Task: "a", Reason: unattestedReason("a", "implementer", 1)}}
		}
		if !reflect.DeepEqual(refused, want) || len(warned) != 0 {
			t.Fatalf("UnattestedSince of a version that takes a's reviewer off, b kept at the type %s, refused %+v and warned %+v, want refused %+v", bType, refused, warned, want)
		}
	}
}

func cmpOr(s, or string) string {
	if s == "" {
		return or
	}
	return s
}
