package plan

import (
	"reflect"
	"strings"
	"testing"
)

func planOf(t *testing.T, version int, tasks ...Task) Plan {
	t.Helper()
	p := Plan{ArtifactID: "plan-md", Version: version}
	held := map[string]bool{}
	for _, task := range tasks {
		held[task.ID] = true
	}
	for _, task := range tasks {
		words := task.Needs
		task.Needs = nil
		for _, word := range words {
			if id := strings.TrimPrefix(word, needWord("")); held[id] {
				task.Needs = append(task.Needs, id)
			} else {
				task.Unresolved = append(task.Unresolved, word)
			}
		}
		p.Tasks = append(p.Tasks, task)
	}
	return p
}

func stepsOf(t *testing.T, words string) []Step {
	t.Helper()
	steps, err := ParseSteps(words)
	if err != nil {
		t.Fatal(err)
	}
	return steps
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
	task := func(steps, text string, needs ...string) Task {
		return Task{ID: "a", Steps: stepsOf(t, steps), Text: text, Needs: needs}
	}
	other := Task{ID: "b", Steps: stepsOf(t, "implementer"), Text: "Do the other change."}
	held := planOf(t, 1, task("implementer reviewer", "Do the change."), other)
	elementAdded := planOf(t, 2, task("implementer reviewer", "Do the change."), other)
	elementAdded.Elements = []Element{{ID: "e1", Of: "a", Under: "a"}}

	for _, tc := range []struct {
		name string
		next Plan
		want []string
	}{
		{name: "the same tasks", next: planOf(t, 2, task("implementer reviewer", "Do the change."), other), want: []string{}},
		{name: "the steps", next: planOf(t, 2, task("implementer tester reviewer", "Do the change."), other), want: []string{"a"}},
		{name: "the text", next: planOf(t, 2, task("implementer reviewer", "Do the change, and its test."), other), want: []string{"a"}},
		{name: "needs added", next: planOf(t, 2, task("implementer reviewer", "Do the change.", needWord("b")), other), want: []string{"a"}},
		{name: "the steps taken away", next: planOf(t, 2, task("", "Do the change."), other), want: []string{"a"}},
		{name: "an element outside the task", next: elementAdded, want: []string{}},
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
	next := planOf(t, 1, task("implementer reviewer", "Do the change."))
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
	version := func(version int, roles ...PlanRole) Plan {
		p := planOf(t, version,
			Task{ID: "a", Steps: stepsOf(t, "implementer prober"), Text: "Do the change and probe it."},
			Task{ID: "b", Steps: stepsOf(t, "implementer"), Text: "Do another change."})
		p.Roles = roles
		return p
	}
	prober := func(kind Type, model, prompt string) PlanRole {
		return PlanRole{Name: "prober", Type: kind, Model: model, Prompt: prompt}
	}
	held := version(1, prober(TypeTesting, "m", "Probe."))

	for _, tc := range []struct {
		name string
		next Plan
		want []string
	}{
		{name: "the prompt", next: version(2, prober(TypeTesting, "m", "Probe again.")), want: []string{"a"}},
		{name: "the model", next: version(2, prober(TypeTesting, "n", "Probe.")), want: []string{"a"}},
		{name: "the type", next: version(2, prober(TypeReview, "m", "Probe.")), want: []string{"a"}},
		{name: "a role no step names added", next: version(2, prober(TypeTesting, "m", "Probe."),
			PlanRole{Name: "critic", Type: TypeReview, Prompt: "Criticise."}), want: []string{}},
		{name: "the role taken away", next: version(2), want: []string{"a"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, changes := CompareTasks(held, tc.next, nil)
			if !reflect.DeepEqual(changes.Changed, tc.want) {
				t.Fatalf("changed tasks = %#v, want %#v", changes.Changed, tc.want)
			}
		})
	}
}
