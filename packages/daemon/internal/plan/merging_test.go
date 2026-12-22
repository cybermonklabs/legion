package plan

import (
	"slices"
	"testing"
)

func TestAPlanTaskWithoutImplementationMergesOnlyWhenItsNeedsSupplyWork(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		first Step
		want  []string
	}{
		{"only workless needs", Step{Role: "acceptance", Key: "owner"}, nil},
		{"implementation through a need", Step{Role: "implementer"}, []string{"c"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tasks := []Task{
				{ID: "a", Steps: []Step{tc.first}},
				{ID: "b", Needs: []string{"a"}, Steps: []Step{{Role: "acceptance", Key: "owner"}}},
				{ID: "c", Needs: []string{"b"}, Steps: []Step{{Role: "acceptance", Key: "owner"}}},
			}
			if got := Merging(tasks, func(t Task) bool { return taskImplements(t, builtin.Roles) }); !slices.Equal(got, tc.want) {
				t.Fatalf("Merging = %q, want %q", got, tc.want)
			}
		})
	}
}

// tasksAToE is the tasks of planOfTasksAToE, where c needs b, d needs a and c, and e needs d, and
// where task b says merges when bMerges is true.
func tasksAToE(t *testing.T, bMerges bool) []Task {
	t.Helper()
	tasks := planOfTasksAToE(t).Tasks
	tasks[1].Merges = bMerges
	return tasks
}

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
			planOf(t, 1, Block{ID: "a", Type: TaskBlockType, Attributes: map[string]string{"merges": "false"}, Text: "Do it."}).Tasks, nil},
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

func taskImplements(task Task, roles map[string]RoleDef) bool {
	return slices.ContainsFunc(StepsOf(task, defaultSteps), func(step Step) bool {
		return roles[step.Role].Type == TypeImplementation
	})
}
