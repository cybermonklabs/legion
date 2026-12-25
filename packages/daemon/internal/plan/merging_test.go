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

func TestMergeDefaultsDistinguishChecksFromProducers(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		consumerSteps string
		deliveryMark  string
		want          []string
	}{
		{"check-only consumer", "tester reviewer", "", []string{"delivery"}},
		{"producing consumer", "implementer tester reviewer", "", []string{"consumer"}},
		{"legacy consumer without named steps", "", "", []string{"consumer"}},
		{"explicit merge despite a producing consumer", "implementer tester reviewer", "true", []string{"consumer", "delivery"}},
		{"explicit opt-out despite a check-only consumer", "tester reviewer", "false", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			delivery := stepsNeeding("delivery", "implementer")
			if tc.deliveryMark != "" {
				delivery.Attributes["merges"] = tc.deliveryMark
			}
			consumer := stepsNeeding("consumer", tc.consumerSteps, "delivery")
			if tc.consumerSteps == "" {
				delete(consumer.Attributes, "steps")
			}
			p := planOf(t, 1, delivery, consumer)
			if got := Merging(p.Tasks); !slices.Equal(got, tc.want) {
				t.Errorf("merging tasks = %q, want %q", got, tc.want)
			}
		})
	}
}
