package plan

import (
	"slices"
	"testing"
)

// tasksAToE is the tasks of planOfTasksAToE, where c needs b, d needs a and c, and e needs d, and
// where task b says merges when bMerges is true.
func tasksAToE(t *testing.T, bMerges bool) []Task {
	t.Helper()
	tasks := planOfTasksAToE(t).Tasks
	tasks[1].Merges = bMerges
	return tasks
}

// The work of a task merges by itself where its block says merges, and where it is a task of the
// top level that no other task needs, in id order. A task that says merges merges though another
// task needs it. A task of the top level that no task needs merges though its block writes
// merges="false". A part of another task (PartOf) is no task of the top level, so it merges only
// where its block says merges.
//
// The faults it catches are a task that says merges and is needed, held back (its control: the
// tasks that no task needs alone, under which the tasks a to e with b saying merges give [e]), and a
// task that no task needs whose block writes merges="false", held back (its control: the tasks that
// say merges alone, under which the tasks a to e give none).
func TestATaskMergesWhenItSaysSoAndWhenNoTaskNeedsIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		tasks []Task
		want  []string
	}{
		{"the tasks a to e", tasksAToE(t, false), []string{"e"}},
		{"the tasks a to e, where b says merges", tasksAToE(t, true), []string{"b", "e"}},
		{"four tasks with no needs", []Task{{ID: "a"}, {ID: "b"}, {ID: "c"}, {ID: "d"}}, []string{"a", "b", "c", "d"}},
		{"tasks out of id order, where d needs c", []Task{{ID: "c"}, {ID: "d", Needs: []string{"c"}}, {ID: "a"}, {ID: "g"}, {ID: "x"}, {ID: "y"}},
			[]string{"a", "d", "g", "x", "y"}},
		{"a task that no task needs, whose block writes merges=\"false\"",
			planOf(t, 1, Block{ID: "a", Type: TaskBlockType, Attributes: map[string]string{"merges": "false"}, Text: "Do it."}).Tasks, []string{"a"}},
		{"a needed task whose block writes merges=\"false\"", planOf(t, 1,
			Block{ID: "a", Type: TaskBlockType, Attributes: map[string]string{"merges": "false"}, Text: "Do it."},
			Block{ID: "b", Type: TaskBlockType, Attributes: map[string]string{"needs": "a"}, Text: "Do the next thing."},
		).Tasks, []string{"b"}},
		{"one task, with no merges", []Task{{ID: "a"}}, []string{"a"}},
		{"a plan with implementation work and a task with neither implementation nor needs",
			[]Task{{ID: "a"}, {ID: "b", Steps: []Step{{Role: "reviewer"}}}}, []string{"a"}},
		{"saying merges does not give a task work to merge",
			[]Task{{ID: "a", Merges: true, Steps: []Step{{Role: "reviewer"}}}}, nil},
		{"f and its part f1, which no task needs", []Task{{ID: "f"}, {ID: "f1", PartOf: "f"}}, []string{"f"}},
		{"f and its part f1, which says merges", []Task{{ID: "f"}, {ID: "f1", PartOf: "f", Merges: true}}, []string{"f", "f1"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := Merging(tc.tasks, func(t Task) bool { return taskImplements(t, builtin.Roles) }); !slices.Equal(got, tc.want) {
				t.Fatalf("Merging = %q, want %q", got, tc.want)
			}
		})
	}
}

// The control counts unused parts as sinks, even when the part merges only by explicit request.
func TestPartsAreNotSinks(t *testing.T) {
	t.Parallel()
	tasks := []Task{{ID: "f", Owner: "architect"}, {ID: "f1", PartOf: "f"}, {ID: "f2", PartOf: "f", Merges: true}, {ID: "h", Needs: []string{"f"}}}
	if got := Sinks(tasks); !slices.Equal(got, []string{"h"}) {
		t.Errorf("Sinks = %q, want [h]", got)
	}
	if got := Merging(tasks, func(t Task) bool { return taskImplements(t, builtin.Roles) }); !slices.Equal(got, []string{"f2", "h"}) {
		t.Errorf("Merging = %q, want [f2 h]", got)
	}
}

// The control ignores the merge context and gives the child's unneeded top-level task a merge.
func TestABoundChildInPartsOnlyModeMergesOnlyByRequest(t *testing.T) {
	t.Parallel()
	tasks := []Task{
		{ID: "f", Owner: "architect"},
		{ID: "f1", PartOf: "f", Merges: true},
		{ID: "f2", PartOf: "f"},
	}
	if got := MergingIn(tasks, true); !slices.Equal(got, []string{"f1"}) {
		t.Errorf("MergingIn(parts only) = %q, want [f1]", got)
	}
	if got := MergingIn(tasks, false); !slices.Equal(got, []string{"f", "f1"}) {
		t.Errorf("MergingIn(ordinary) = %q, want [f f1]", got)
	}
	tasks[1].Merges = false
	if got := MergingIn(tasks, true); len(got) != 0 {
		t.Errorf("MergingIn(parts only, no explicit merges) = %q, want none", got)
	}
	// With neither part selecting its own merge, removing the parent merge context must not
	// turn either of the unneeded parts into a merging task. The group itself remains a sink.
	if got := MergingIn(tasks, false); !slices.Equal(got, []string{"f"}) {
		t.Errorf("MergingIn(ordinary, no explicit merges) = %q, want [f]", got)
	}
}
