package plan

import (
	"slices"
	"testing"
)

// tasksAToE is the five tasks a to e, where c needs b, d needs a and c, and e needs d, and where
// task b says merges when merges is "b".
func tasksAToE(merges string) []Task {
	return []Task{{ID: "a"}, {ID: "b", Merges: merges == "b"}, {ID: "c", Needs: []string{"b"}},
		{ID: "d", Needs: []string{"a", "c"}}, {ID: "e", Needs: []string{"d"}}}
}

// fourApart is four tasks that need no task.
var fourApart = []Task{{ID: "a"}, {ID: "b"}, {ID: "c"}, {ID: "d"}}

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
		{"the tasks a to e", tasksAToE(""), []string{"e"}},
		{"the tasks a to e, where b says merges", tasksAToE("b"), []string{"b", "e"}},
		{"four tasks with no needs", fourApart, []string{"a", "b", "c", "d"}},
		{"c, d needing c, a, g, x and y", []Task{{ID: "c"}, {ID: "d", Needs: []string{"c"}}, {ID: "a"}, {ID: "g"}, {ID: "x"}, {ID: "y"}},
			[]string{"a", "d", "g", "x", "y"}},
		{"a task that no task needs, whose block writes merges=\"false\"",
			planOf(t, 1, Block{ID: "a", Type: TaskBlockType, Attributes: map[string]string{"merges": "false"}, Text: "Do it."}).Tasks, []string{"a"}},
		{"a needed task whose block writes merges=\"false\"", planOf(t, 1,
			Block{ID: "a", Type: TaskBlockType, Attributes: map[string]string{"merges": "false"}, Text: "Do it."},
			Block{ID: "b", Type: TaskBlockType, Attributes: map[string]string{"needs": "a"}, Text: "Do the next thing."},
		).Tasks, []string{"b"}},
		{"one task, with no merges", []Task{{ID: "a"}}, []string{"a"}},
		{"f and its part f1, which no task needs", []Task{{ID: "f"}, {ID: "f1", PartOf: "f"}}, []string{"f"}},
		{"f and its part f1, which says merges", []Task{{ID: "f"}, {ID: "f1", PartOf: "f", Merges: true}}, []string{"f", "f1"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := Merging(tc.tasks); !slices.Equal(got, tc.want) {
				t.Fatalf("Merging = %q, want %q", got, tc.want)
			}
		})
	}
}

// A part is no sink of its plan: the task it is a part of merges its work, and a task outside that
// task needs the whole task, never a part of it (dispatch://INFRA-3570/spec#b-w-nested). So task f,
// with a sub-owner and the parts f1 and f2, and task h, which needs f, merge at one task, h, though
// no task needs f1 or f2. The fault is a part counted as a sink, which makes every plan with parts
// one whose work merges in several places; the control is a Merging without its `PartOf == ""`,
// whose answer is the three tasks f1, f2 and h.
func TestAPartIsNoSinkOfThePlan(t *testing.T) {
	t.Parallel()
	read := planOf(t, 1, under("f", "", "architect"), under("f1", "f", ""), under("f2", "f", ""), taskNeeding("h", needWord("f")))
	for _, part := range []string{"f1", "f2"} {
		if at := slices.IndexFunc(read.Tasks, func(task Task) bool { return task.ID == part }); at < 0 || read.Tasks[at].PartOf != "f" {
			t.Fatalf("the plan reads %+v, want %s a part of f: the case's own premise", read.Tasks, part)
		}
	}
	if got := Merging(read.Tasks); !slices.Equal(got, []string{"h"}) {
		t.Fatalf("Merging(f with the parts f1 and f2, and h, which needs f) = %q, want [h]: a part is no sink", got)
	}
}
