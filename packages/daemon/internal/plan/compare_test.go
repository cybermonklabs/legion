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

// A later version changes a task when its block says anything else: its steps, its text, or an
// attribute Legion reads, such as `needs`, which it compares as the tasks they name. A version
// that changes only the prose outside the task and role blocks changes no task. A task the held
// plan has and the version does not is gone, and one the version adds is new; both are changed, in
// the order of their ids.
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

func TestChangedTasksComparesPullRequestIdentity(t *testing.T) {
	t.Parallel()
	withWork := func(version int, pull string) Plan {
		return planOf(t, version, Block{ID: "a", Type: TaskBlockType, Attributes: map[string]string{
			"pull_request": pull, "steps": "reviewer acceptance:owner",
		}})
	}
	held := withWork(1, "acme/widgets#41")
	for _, tc := range []struct {
		pull    string
		changed bool
	}{
		{"ACME/WIDGETS#41", false},
		{"acme/widgets#42", true},
		{"acme/other#41", true},
	} {
		t.Run(tc.pull, func(t *testing.T) {
			next := withWork(2, tc.pull)
			if got := len(ChangedTasks(held, next)) != 0; got != tc.changed {
				t.Errorf("ChangedTasks reported a change = %v, want %v", got, tc.changed)
			}
			if got := next.Tasks[0].PullRequest.String(); got != tc.pull {
				t.Errorf("task's pull request = %q, want %q", got, tc.pull)
			}
		})
	}
}

// An element naming a pull request gives no work and no refusal: Legion carries out no element.
func TestAnElementNamingAPullRequestIsTaken(t *testing.T) {
	t.Parallel()
	p := planOf(t, 1,
		stepsNeeding("a", "implementer reviewer acceptance:owner"),
		withParent(Block{ID: "e", Type: TaskBlockType, Attributes: map[string]string{"pull_request": "acme/widgets#41"}}, "a"),
	)
	want := []Element{{ID: "e", Of: "a", Under: "a"}}
	if !reflect.DeepEqual(p.Elements, want) {
		t.Errorf("elements = %+v, want %+v", p.Elements, want)
	}
	if got := Refusals(p, builtin); len(got) != 0 {
		t.Errorf("element with pull_request = %v, want the plan to be taken", got)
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
			_, changes := CompareTasks(held, tc.next, nil)
			if !reflect.DeepEqual(changes.Changed, tc.want) {
				t.Fatalf("changed tasks = %#v, want %#v", changes.Changed, tc.want)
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
			got := RunningChange(from, tc.next, "a")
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
