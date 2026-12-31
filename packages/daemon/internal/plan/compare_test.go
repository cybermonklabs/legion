package plan

import (
	"reflect"
	"testing"
)

func planOf(t *testing.T, version int, blocks ...Block) Plan {
	t.Helper()
	p, err := FromBlocks("plan-md", planDocument, version, blocks)
	if err != nil {
		t.Fatalf("FromBlocks(version %d): %v", version, err)
	}
	return p
}

func TestAnUncomparedPlanRemovesNoTasks(t *testing.T) {
	var changes TaskChanges
	if changes.Removes("a") {
		t.Fatal("a plan that was not compared removes task a")
	}
}

func TestCompareTasksKeepsTheBlockOfAContinuingTask(t *testing.T) {
	held := Plan{Version: 3, Tasks: []Task{{ID: "a", BlockID: "a@1"}}}
	removable := func(string) bool { return false }
	notRemovable := func(slug string) bool { return slug == "a" }
	for _, tc := range []struct {
		name      string
		block     string
		keepsHeld func(string) bool
		wantBlock string
		replaces  bool
	}{
		{name: "occurrence predates the held version", block: "a@2", keepsHeld: removable, wantBlock: "a@1"},
		{name: "held task cannot be removed", block: "a@4", keepsHeld: notRemovable, wantBlock: "a@1"},
		{name: "held task can be removed", block: "a@4", keepsHeld: removable, wantBlock: "a@4", replaces: true},
		{name: "comparison without normalization", block: "a@2", wantBlock: "a@2"},
		{name: "next block has no identity", keepsHeld: notRemovable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			next := Plan{Version: 4, Tasks: []Task{{ID: "a", BlockID: tc.block}}}
			normalized, changes := CompareTasks(held, next, tc.keepsHeld)
			if got := normalized.Tasks[0].BlockID; got != tc.wantBlock {
				t.Errorf("compared block ID = %q, want %q", got, tc.wantBlock)
			}
			if got := next.Tasks[0].BlockID; got != tc.block {
				t.Errorf("input block ID changed from %q to %q", tc.block, got)
			}
			if got := changes.Replaces("a"); got != tc.replaces {
				t.Errorf("replaces task a = %v, want %v", got, tc.replaces)
			}
		})
	}
}

func TestCompareTasksReadsStepsTextAndAttributes(t *testing.T) {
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
			_, changes := CompareTasks(held, tc.next, nil)
			if !reflect.DeepEqual(changes.Changed, tc.want) {
				t.Fatalf("changed tasks = %#v, want %#v", changes.Changed, tc.want)
			}
		})
	}

	defaults, _ := ParseSteps("planner implementer tester reviewer acceptance:owner")
	heldDefault := Plan{Tasks: []Task{{ID: "default", Steps: defaults, Text: "The project's default steps."}}}
	next := planOf(t, 1, task(map[string]string{"steps": "implementer reviewer"}, "Do the change."))
	_, changes := CompareTasks(heldDefault, next, nil)
	if got, want := changes.Changed, []string{"a", "default"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("changed tasks = %#v, want %#v (one new, one gone)", got, want)
	}
	_, empty := CompareTasks(heldDefault, Plan{}, nil)
	if !empty.Removes("default") {
		t.Fatal("a comparison with an empty plan did not remove task default")
	}
}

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
			_, changes := CompareTasks(held, tc.next, nil)
			if !reflect.DeepEqual(changes.Changed, tc.want) {
				t.Fatalf("changed tasks = %#v, want %#v", changes.Changed, tc.want)
			}
		})
	}
}
