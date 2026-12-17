package plan

import (
	"reflect"
	"strings"
	"testing"
)

// planOf is the plan FromBlocks reads from blocks, which the test fails on when it cannot.
func planOf(t *testing.T, version int, blocks ...Block) Plan {
	t.Helper()
	p, err := FromBlocks("plan-md", planDocument, version, blocks)
	if err != nil {
		t.Fatalf("FromBlocks(version %d): %v", version, err)
	}
	return p
}

// A later version changes a task when its block says anything else: its steps, its text, or an
// attribute Legion reads, such as `needs`, which it compares as the tasks they name. A version
// that changes only the prose outside the task and role blocks changes no task. A task the held
// plan has and the version does not is gone, and one the version adds is new; both are changed, in
// the order of their ids.
func TestChangedTasksReadsStepsTextAndAttributes(t *testing.T) {
	intro := Block{ID: "intro", Type: "paragraph", Text: "Why the plan is so."}
	task := func(attributes map[string]string, text string) Block {
		return Block{ID: "a", Type: "plan_task", Attributes: attributes, Text: text}
	}
	other := Block{ID: "b", Type: "plan_task", Attributes: map[string]string{"steps": "implementer"}, Text: "Do the other change."}
	held := planOf(t, 1, intro, task(map[string]string{"steps": "implementer reviewer"}, "Do the change."), other)

	for _, tc := range []struct {
		name string
		next Plan
		want []string
	}{
		{name: "the same blocks", next: planOf(t, 2, intro, task(map[string]string{"steps": "implementer reviewer"}, "Do the change."), other), want: []string{}},
		{name: "the steps", next: planOf(t, 2, intro, task(map[string]string{"steps": "implementer tester reviewer"}, "Do the change."), other), want: []string{"a"}},
		{name: "the text", next: planOf(t, 2, intro, task(map[string]string{"steps": "implementer reviewer"}, "Do the change, and its test."), other), want: []string{"a"}},
		{name: "needs added", next: planOf(t, 2, intro, task(map[string]string{"steps": "implementer reviewer", "needs": "dispatch://ACME-1/artifact/plan-md#b-b"}, "Do the change."), other), want: []string{"a"}},
		{name: "the steps taken away", next: planOf(t, 2, intro, task(nil, "Do the change."), other), want: []string{"a"}},
		{name: "a paragraph outside the block", next: planOf(t, 2, Block{ID: "intro", Type: "paragraph", Text: "Why the plan is so, said again."},
			task(map[string]string{"steps": "implementer reviewer"}, "Do the change."), other), want: []string{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := ChangedTasks(held, tc.next); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("ChangedTasks = %#v, want %#v", got, tc.want)
			}
		})
	}

	defaults, _ := ParseSteps("planner implementer tester reviewer acceptance:owner")
	heldDefault := Plan{Tasks: []Task{{ID: "default", Steps: defaults, Text: "The project's default steps."}}}
	next := planOf(t, 1, task(map[string]string{"steps": "implementer reviewer"}, "Do the change."))
	if got, want := ChangedTasks(heldDefault, next), []string{"a", "default"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("ChangedTasks(default, {a}) = %#v, want %#v (one new, one gone)", got, want)
	}
}

// A later version that changes a role the plan defines changes each task with a step that names
// it: its prompt, its model, its type, or the role block taken away. A role added that no step
// names changes no task. So a version that would give a running agent another prompt or another
// model changes its task, and the workflow refuses it while the task runs.
func TestAChangedRoleChangesTheTasksThatNameIt(t *testing.T) {
	a := Block{ID: "a", Type: TaskBlockType, Attributes: map[string]string{"steps": "implementer prober"}, Text: "Do the change and probe it."}
	b := Block{ID: "b", Type: TaskBlockType, Attributes: map[string]string{"steps": "implementer"}, Text: "Do another change."}
	prober := func(attributes map[string]string, prompt string) Block {
		return Block{ID: "prober", Type: RoleBlockType, Attributes: attributes, Text: prompt}
	}
	held := planOf(t, 1, a, b, prober(map[string]string{"type": "testing", "model": "m"}, "Probe."))

	for _, tc := range []struct {
		name string
		next Plan
		want []string
	}{
		{name: "the prompt", next: planOf(t, 2, a, b, prober(map[string]string{"type": "testing", "model": "m"}, "Probe again.")), want: []string{"a"}},
		{name: "the model", next: planOf(t, 2, a, b, prober(map[string]string{"type": "testing", "model": "n"}, "Probe.")), want: []string{"a"}},
		{name: "the type", next: planOf(t, 2, a, b, prober(map[string]string{"type": "review", "model": "m"}, "Probe.")), want: []string{"a"}},
		{name: "a role no step names added", next: planOf(t, 2, a, b, prober(map[string]string{"type": "testing", "model": "m"}, "Probe."),
			Block{ID: "critic", Type: RoleBlockType, Attributes: map[string]string{"type": "review"}, Text: "Criticise."}), want: []string{}},
		{name: "the role block taken away", next: planOf(t, 2, a, b), want: []string{"a"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := ChangedTasks(held, tc.next); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("ChangedTasks = %#v, want %#v", got, tc.want)
			}
		})
	}
}

// A running task takes a later version that changes its text, `serves`, which says what the task
// is for, or `size`, the task's estimate: Legion carries out neither. It takes a change of each of
// its steps after the one it stands at, and of who runs that step's next attempt in the same phase
// (design row 2, R16): `implementer reviewer` standing at step 2 takes `implementer reviewer:r2`.
// A change of a step that started, of the phase of the step it stands at, of any step where it
// stands at no step (its retro), every other change of its block, and its removal, are refused,
// with a reason that names the task and says that it runs. So is a change of the block its
// `parent` names, from one requirement to another, and a parent added or removed. A pin of the
// same parent (`@v<N>`) names a version of the same block and no other block, so it changes
// nothing. A `needs` word added is refused wherever FromBlocks files it: as a task of the version
// (Needs), as an element of it (ElementNeeds), or as a word that names neither (Unresolved).
func TestARunningTaskTakesAChangeOfItsTextAndOfWhatHasNotStarted(t *testing.T) {
	attributes := func(changes ...string) map[string]string {
		held := map[string]string{"steps": "implementer reviewer", "serves": "dispatch://ACME-1/spec#b-r1"}
		for i := 0; i < len(changes); i += 2 {
			held[changes[i]] = changes[i+1]
		}
		return held
	}
	task := func(attributes map[string]string, text string) Block {
		return Block{ID: "a", Type: TaskBlockType, Attributes: attributes, Text: text}
	}
	held := planOf(t, 1, task(attributes(), "Text one."))
	const r1, r2 = "dispatch://ACME-1/spec#b-r1", "dispatch://ACME-1/spec#b-r2"
	underR1 := planOf(t, 1, task(attributes("parent", r1), "Text one."))

	for _, tc := range []struct {
		name string
		// held is the version in force, the plan held above where it holds no task.
		held Plan
		next Plan
		// at is the step task a stands at, 1 where 0.
		at      int
		refused bool
	}{
		{name: "the text alone", next: planOf(t, 2, task(attributes(), "Text two."))},
		{name: "serves alone", next: planOf(t, 2, task(attributes("serves", "dispatch://ACME-1/spec#b-r2"), "Text one."))},
		{name: "size alone", next: planOf(t, 2, task(attributes("size", "2h"), "Text one."))},
		{name: "a step after the running one", next: planOf(t, 2, task(attributes("steps", "implementer tester reviewer"), "Text one."))},
		{name: "the running step's agent", at: 2, next: planOf(t, 2, task(attributes("steps", "implementer reviewer:r2"), "Text one."))},
		{name: "the running step's phase", at: 2, next: planOf(t, 2, task(attributes("steps", "implementer tester"), "Text one.")), refused: true},
		{name: "a step that started", at: 2, next: planOf(t, 2, task(attributes("steps", "planner reviewer"), "Text one.")), refused: true},
		{name: "a step at the retro", at: -1, next: planOf(t, 2, task(attributes("steps", "implementer reviewer tester"), "Text one.")), refused: true},
		{name: "a need of a task of the version", next: planOf(t, 2, task(attributes("needs", "dispatch://ACME-1/artifact/plan-md#b-b"), "Text one."),
			Block{ID: "b", Type: TaskBlockType, Attributes: attributes(), Text: "Text of b."}), refused: true},
		{name: "a need of an element", next: planOf(t, 2, task(attributes("needs", "dispatch://ACME-1/artifact/plan-md#b-e1"), "Text one."),
			withParent(Block{ID: "e1", Type: TaskBlockType, Text: "An element of a."}, "a")), refused: true},
		{name: "a need that names no task", next: planOf(t, 2, task(attributes("needs", "dispatch://ACME-1/artifact/plan-md#b-gone"), "Text one.")), refused: true},
		{name: "owner", next: planOf(t, 2, task(attributes("owner", "sub-architect"), "Text one.")), refused: true},
		{name: "the task it is a part of", next: planOf(t, 2, Block{ID: "f", Type: TaskBlockType, Attributes: map[string]string{"owner": "sub-architect"}, Text: "Text of f."},
			withParent(Block{ID: "a", Type: TaskBlockType, Attributes: attributes(), Text: "Text one."}, "f")), refused: true},
		{name: "merges", next: planOf(t, 2, task(attributes("merges", "true"), "Text one.")), refused: true},
		{name: "the task removed", next: planOf(t, 2, Block{ID: "b", Type: TaskBlockType, Attributes: attributes(), Text: "Text one."}), refused: true},
		{name: "from r1 to r2", held: underR1, next: planOf(t, 2, task(attributes("parent", r2), "Text one.")), refused: true},
		{name: "a parent added", next: planOf(t, 2, task(attributes("parent", r1), "Text one.")), refused: true},
		{name: "a parent removed", held: underR1, next: planOf(t, 2, task(attributes(), "Text one.")), refused: true},
		{name: "the same parent, a new text", held: underR1, next: planOf(t, 2, task(attributes("parent", r1), "Text two."))},
		{name: "the same parent, pinned", held: underR1, next: planOf(t, 2, task(attributes("parent", r1+"@v3"), "Text two."))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			from := tc.held
			if from.Tasks == nil {
				from = held
			}
			at := tc.at
			switch at {
			case 0:
				at = 1
			case -1:
				at = 0
			}
			got := RunningChange(from, tc.next, "a", at)
			if !tc.refused {
				if got != nil {
					t.Fatalf("RunningChange = %+v, want the change taken", *got)
				}
				return
			}
			if got == nil {
				t.Fatal("RunningChange took the change, want it refused")
			}
			if got.Task != "a" || !strings.Contains(got.Reason, "task a is running") {
				t.Fatalf("RunningChange = %+v, want a refusal of task a whose reason says that task a is running", *got)
			}
		})
	}
}

// A task of the project's default steps names no step in its block, in either version, wherever
// it stands, so a later version that changes its text alone is taken at each place it can stand
// (keepsStarted keeps the steps both versions name as they were). The control is the same task
// given steps in the later version alone while it stands at step 2: what started cannot be read
// from its block, so the change is refused.
func TestARunningTaskOfTheDefaultStepsTakesAChangeOfItsText(t *testing.T) {
	block := func(attributes map[string]string, text string) Block {
		return Block{ID: "a", Type: TaskBlockType, Attributes: attributes, Text: text}
	}
	held := planOf(t, 1, block(map[string]string{}, "Text one."))
	for at := 0; at <= 5; at++ {
		if got := RunningChange(held, planOf(t, 2, block(map[string]string{}, "Text two.")), "a", at); got != nil {
			t.Errorf("RunningChange of the text of a task of the default steps at step %d = %+v, want it taken", at, *got)
		}
	}
	if got := RunningChange(held, planOf(t, 2, block(map[string]string{"steps": "implementer reviewer"}, "Text two.")), "a", 2); got == nil {
		t.Error("RunningChange took steps given to a task of the default steps at step 2, want it refused")
	}
}

// StepsChange says a task's steps are written anew where a later version names other steps for it
// or defines otherwise a role one of its steps names: the stored step carries its role's type. A
// version that keeps the steps and the roles changes none.
func TestStepsChangeReadsTheRolesTheStepsName(t *testing.T) {
	steps := func(words string) Plan {
		return planOf(t, 1, Block{ID: "a", Type: TaskBlockType, Attributes: map[string]string{"steps": words}, Text: "Build and check."})
	}
	critic := func(p Plan, typ Type) Plan {
		p.Roles = []PlanRole{{Name: "critic", Type: typ, Prompt: "Check the change."}}
		return p
	}
	held := critic(steps("implementer critic"), TypeReview)
	for _, tc := range []struct {
		name string
		next Plan
		want bool
	}{
		{name: "the same steps and roles", next: critic(steps("implementer critic"), TypeReview)},
		{name: "another step", next: critic(steps("implementer critic reviewer"), TypeReview), want: true},
		{name: "the critic of another type", next: critic(steps("implementer critic"), TypeTesting), want: true},
	} {
		if got := StepsChange(held, tc.next, "a"); got != tc.want {
			t.Errorf("StepsChange(%s) = %t, want %t", tc.name, got, tc.want)
		}
	}
}
