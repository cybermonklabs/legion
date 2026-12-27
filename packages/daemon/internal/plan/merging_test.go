package plan

import (
	"slices"
	"testing"
)

func tasksAToE(t *testing.T, bMerges bool) []Task {
	t.Helper()
	tasks := planOfTasksAToE(t).Tasks
	tasks[1].Merges = bMerges
	return tasks
}

func everyTaskProduces(Task) bool { return true }

func producesExcept(ids ...string) func(Task) bool {
	return func(task Task) bool { return !slices.Contains(ids, task.ID) }
}

func TestATaskMergesWhenItSaysSoAndWhenNoTaskNeedsIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		tasks    []Task
		produces func(Task) bool
		want     []string
	}{
		{"the tasks a to e", tasksAToE(t, false), everyTaskProduces, []string{"e"}},
		{"the tasks a to e, where b says merges", tasksAToE(t, true), everyTaskProduces, []string{"b", "e"}},
		{"four tasks with no needs", []Task{{ID: "a"}, {ID: "b"}, {ID: "c"}, {ID: "d"}}, everyTaskProduces, []string{"a", "b", "c", "d"}},
		{"tasks out of id order, where d needs c", []Task{{ID: "c"}, {ID: "d", Needs: []string{"c"}}, {ID: "a"}, {ID: "g"}, {ID: "x"}, {ID: "y"}},
			everyTaskProduces, []string{"a", "d", "g", "x", "y"}},
		{"a task that no task needs, whose block writes merges=\"false\"",
			planOf(t, 1, Block{ID: "a", Type: TaskBlockType, Attributes: map[string]string{"merges": "false"}, Text: "Do it."}).Tasks,
			everyTaskProduces, nil},
		{"a needed task whose block writes merges=\"false\"", planOf(t, 1,
			Block{ID: "a", Type: TaskBlockType, Attributes: map[string]string{"merges": "false"}, Text: "Do it."},
			Block{ID: "b", Type: TaskBlockType, Attributes: map[string]string{"needs": "a"}, Text: "Do the next thing."},
		).Tasks, everyTaskProduces, []string{"b"}},
		{"one task, with no merges", []Task{{ID: "a"}}, everyTaskProduces, []string{"a"}},
		{"f and its part f1, which no task needs", []Task{{ID: "f"}, {ID: "f1", PartOf: "f"}}, everyTaskProduces, []string{"f"}},
		{"f and its part f1, which says merges", []Task{{ID: "f"}, {ID: "f1", PartOf: "f", Merges: true}}, everyTaskProduces, []string{"f", "f1"}},
		{"a check-only consumer leaves the merge with the producer it needs",
			[]Task{{ID: "a"}, {ID: "c", Needs: []string{"a"}}}, producesExcept("c"), []string{"a"}},
		{"a producing consumer takes the merge of the input it needs",
			[]Task{{ID: "a"}, {ID: "d", Needs: []string{"a"}}}, everyTaskProduces, []string{"d"}},
		{"a check-only consumer of a check-only consumer leaves both unmerged but the producer merging",
			[]Task{{ID: "a"}, {ID: "c", Needs: []string{"a"}}, {ID: "r", Needs: []string{"c"}}}, producesExcept("c", "r"), []string{"a"}},
		{"a check-only task that says merges still merges",
			[]Task{{ID: "a"}, {ID: "c", Needs: []string{"a"}, Merges: true}}, producesExcept("c"), []string{"a", "c"}},
		{"a producer that says it does not merge leaves no merge to its checker",
			[]Task{{ID: "a", DoesNotMerge: true}, {ID: "c", Needs: []string{"a"}}}, producesExcept("c"), nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := Merging(tc.tasks, tc.produces); !slices.Equal(got, tc.want) {
				t.Fatalf("Merging = %q, want %q", got, tc.want)
			}
		})
	}
}
