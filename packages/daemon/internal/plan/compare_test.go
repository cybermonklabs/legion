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

// A running task takes a later version that changes its text alone, `serves`, which says what the
// task is for, or `size`, the task's estimate: Legion carries out neither. Every other change of
// its block, and its removal, is refused, with a reason that names the task and says that it runs.
// So is a change of the block its `parent` names, from one requirement to another, and a parent
// added or removed. A pin of the same parent (`@v<N>`) names a version of the same block and no
// other block, so it changes nothing. A `needs` word added is refused wherever FromBlocks files it:
// as a task of the version (Needs), as an element of it (ElementNeeds), or as a word that names
// neither (Unresolved).
func TestARunningTaskTakesAChangeOfItsTextAlone(t *testing.T) {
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
		held    Plan
		next    Plan
		refused bool
	}{
		{name: "the text alone", next: planOf(t, 2, task(attributes(), "Text two."))},
		{name: "serves alone", next: planOf(t, 2, task(attributes("serves", "dispatch://ACME-1/spec#b-r2"), "Text one."))},
		{name: "size alone", next: planOf(t, 2, task(attributes("size", "2h"), "Text one."))},
		{name: "the steps", next: planOf(t, 2, task(attributes("steps", "implementer tester reviewer"), "Text one.")), refused: true},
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
			got := RunningChange(from, tc.next, "a", false)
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

// A running task whose attester reported a defect of the task and holds its verdict takes a later
// version that only gives it needs on tasks the same version adds, beside a change of its text
// (Main's decision, INFRA-3570): the task then waits for those tasks. Every other change of such a
// task stays refused: its steps, a need on a task the held version already holds, a need it loses,
// its removal. A running task whose defect does not hold takes no such need.
func TestARunningTaskWhoseDefectHoldsGainsOnlyNeedsOnTasksTheVersionAdds(t *testing.T) {
	const needE, needG = "dispatch://ACME-1/artifact/plan-md#b-e", "dispatch://ACME-1/artifact/plan-md#b-g"
	f := func(steps, needs, text string) Block {
		attributes := map[string]string{"steps": steps}
		if needs != "" {
			attributes["needs"] = needs
		}
		return Block{ID: "f", Type: TaskBlockType, Attributes: attributes, Text: text}
	}
	e := Block{ID: "e", Type: TaskBlockType, Attributes: map[string]string{"steps": "implementer"}, Text: "Build e."}
	g := Block{ID: "g", Type: TaskBlockType, Attributes: map[string]string{"steps": "implementer"}, Text: "Fix the defect f reported."}
	held := planOf(t, 1, e, f("tester", "", "Test the change."))
	for _, tc := range []struct {
		name       string
		held       Plan
		next       Plan
		defectHeld bool
		taken      bool
	}{
		{name: "a need on a task the version adds", next: planOf(t, 2, e, f("tester", needG, "Test the change."), g), defectHeld: true, taken: true},
		{name: "that need and a new text", next: planOf(t, 2, e, f("tester", needG, "Test the change and its fix."), g), defectHeld: true, taken: true},
		{name: "that need while no defect holds", next: planOf(t, 2, e, f("tester", needG, "Test the change."), g)},
		{name: "that need and new steps", next: planOf(t, 2, e, f("tester reviewer", needG, "Test the change."), g), defectHeld: true},
		{name: "a need on a task the held version holds", next: planOf(t, 2, e, f("tester", needE, "Test the change.")), defectHeld: true},
		{name: "needs on an added task and a held one", next: planOf(t, 2, e, f("tester", needE+" "+needG, "Test the change."), g), defectHeld: true},
		{name: "a need lost for one gained", held: planOf(t, 1, e, f("tester", needE, "Test the change.")),
			next: planOf(t, 2, e, f("tester", needG, "Test the change."), g), defectHeld: true},
		{name: "the task removed", next: planOf(t, 2, e, g), defectHeld: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			from := tc.held
			if from.Tasks == nil {
				from = held
			}
			got := RunningChange(from, tc.next, "f", tc.defectHeld)
			switch {
			case tc.taken && got != nil:
				t.Fatalf("RunningChange = %+v, want the change taken", *got)
			case !tc.taken && got == nil:
				t.Fatal("RunningChange took the change, want it refused")
			case !tc.taken && got.Reason != RunningTaskChanged("f").Reason:
				t.Fatalf("RunningChange = %+v, want RunningTaskChanged of f", *got)
			}
		})
	}
}
