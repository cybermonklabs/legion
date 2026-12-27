package record_test

import (
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/plan"
	. "github.com/sjawhar/legion/daemon/internal/record"
)

func mergeRulePlan(tasks []PlanTask, steps map[string][]string) *StoredPlan {
	stored := &StoredPlan{Tasks: tasks, Steps: map[string][]PlanStep{}}
	for task, roles := range steps {
		for i, role := range roles {
			kind := plan.TypeTesting
			switch role {
			case "implementer":
				kind = plan.TypeImplementation
			case "reviewer":
				kind = plan.TypeReview
			}
			stored.Steps[task] = append(stored.Steps[task], PlanStep{Task: task, Position: i + 1, Role: role, Type: kind})
		}
	}
	return stored
}

func TestACheckOnlyConsumerDoesNotTakeTheMergeOfTheProducerItNeeds(t *testing.T) {
	t.Parallel()
	impl, check := []string{"implementer"}, []string{"tester"}
	for _, tc := range []struct {
		name  string
		tasks []PlanTask
		steps map[string][]string
		want  []string
	}{
		{"a tester that needs the producer leaves the merge with it",
			[]PlanTask{{Task: "a"}, {Task: "c", Needs: []string{"a"}}},
			map[string][]string{"a": impl, "c": check}, []string{"a"}},
		{"a reviewing consumer leaves the merge with the producer",
			[]PlanTask{{Task: "a"}, {Task: "r", Needs: []string{"a"}}},
			map[string][]string{"a": impl, "r": {"reviewer"}}, []string{"a"}},
		{"a producing consumer carries its input's work into its own merge",
			[]PlanTask{{Task: "a"}, {Task: "d", Needs: []string{"a"}}},
			map[string][]string{"a": impl, "d": impl}, []string{"d"}},
		{"a three-task chain of producers merges at its end",
			[]PlanTask{{Task: "a"}, {Task: "b", Needs: []string{"a"}}, {Task: "c", Needs: []string{"b"}}},
			map[string][]string{"a": impl, "b": impl, "c": impl}, []string{"c"}},
		{"a producer needed by both a checker and a producer leaves the merge to the producer",
			[]PlanTask{{Task: "a"}, {Task: "c", Needs: []string{"a"}}, {Task: "d", Needs: []string{"a"}}},
			map[string][]string{"a": impl, "c": check, "d": impl}, []string{"d"}},
		{"a check-only task that says merges keeps its own merge beside the producer's",
			[]PlanTask{{Task: "a"}, {Task: "c", Needs: []string{"a"}, Merges: true}},
			map[string][]string{"a": impl, "c": check}, []string{"a", "c"}},
		{"a producer that says it does not merge gives no merge to its checker",
			[]PlanTask{{Task: "a", DoesNotMerge: true}, {Task: "c", Needs: []string{"a"}}},
			map[string][]string{"a": impl, "c": check}, nil},
		{"a task with no steps of its own takes the default line, which has work to merge",
			[]PlanTask{{Task: "a"}}, nil, []string{"a"}},
		{"a plan in which no task implements keeps the merge with its sink",
			[]PlanTask{{Task: "c"}}, map[string][]string{"c": check}, []string{"c"}},
		{"a check-only task of a plan that has a producer takes no merge of its own",
			[]PlanTask{{Task: "a"}, {Task: "c"}}, map[string][]string{"a": impl, "c": check}, []string{"a"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			stored := mergeRulePlan(tc.tasks, tc.steps)
			if got := stored.MergingTasks(); !slices.Equal(got, tc.want) {
				t.Fatalf("MergingTasks = %v, want %v", got, tc.want)
			}
			for _, task := range tc.tasks {
				if got, want := stored.TaskMerges(task.Task), slices.Contains(tc.want, task.Task); got != want {
					t.Fatalf("TaskMerges(%s) = %t, want %t: it must answer as MergingTasks does", task.Task, got, want)
				}
			}
		})
	}
}

func TestTheMergeRuleKeepsTheDecisionsRunningWorkAlreadyTook(t *testing.T) {
	t.Parallel()
	impl, check := []string{"implementer"}, []string{"tester"}
	steps := map[string][]string{"a": impl, "c": check}
	for _, tc := range []struct {
		name  string
		tasks []PlanTask
		want  []string
	}{
		{"a checker at its merge keeps it while the producer it needs still runs",
			[]PlanTask{{Task: "a", State: TaskRunning, Place: TaskPlace{Kind: PlaceStep, Position: 1}},
				{Task: "c", State: TaskRunning, Place: TaskPlace{Kind: PlaceMerge}}}, []string{"a", "c"}},
		{"a checker at the retro beside its merge keeps it",
			[]PlanTask{{Task: "a", State: TaskRunning, Place: TaskPlace{Kind: PlaceStep, Position: 1}},
				{Task: "c", State: TaskRunning, Place: TaskPlace{Kind: PlaceRetro}}}, []string{"a", "c"}},
		{"a producer whose steps passed with its work carried by its checker's merge gets no merge of its own",
			[]PlanTask{{Task: "a", State: TaskPassed, Place: TaskPlace{Kind: PlaceStep, Position: 1}},
				{Task: "c", State: TaskRunning, Place: TaskPlace{Kind: PlaceMerge}}}, []string{"c"}},
		{"a producer done at its last step gets no second merge of the head its checker delivered",
			[]PlanTask{{Task: "a", State: TaskDone, Place: TaskPlace{Kind: PlaceStep, Position: 1}},
				{Task: "c", State: TaskDone, Place: TaskPlace{Kind: PlaceMerge}}}, []string{"c"}},
		{"a producer that says merges keeps it after its steps pass",
			[]PlanTask{{Task: "a", Merges: true, State: TaskPassed, Place: TaskPlace{Kind: PlaceStep, Position: 1}},
				{Task: "c", State: TaskRunning, Place: TaskPlace{Kind: PlaceMerge}}}, []string{"a", "c"}},
		{"a waiting producer takes the merge its checker never started",
			[]PlanTask{{Task: "a", State: TaskRunning, Place: TaskPlace{Kind: PlaceStep, Position: 1}},
				{Task: "c", State: TaskWaiting}}, []string{"a"}},
		{"a producer whose steps passed hands its merge to the checker still testing",
			[]PlanTask{{Task: "a", State: TaskPassed, Place: TaskPlace{Kind: PlaceStep, Position: 1}},
				{Task: "c", State: TaskRunning, Place: TaskPlace{Kind: PlaceStep, Position: 1}}}, []string{"c"}},
		{"a producer whose steps passed hands its merge to the checker still waiting",
			[]PlanTask{{Task: "a", State: TaskPassed, Place: TaskPlace{Kind: PlaceStep, Position: 1}},
				{Task: "c", State: TaskWaiting}}, []string{"c"}},
		{"a producer done at its last step hands its merge to the checker still testing",
			[]PlanTask{{Task: "a", State: TaskDone, Place: TaskPlace{Kind: PlaceStep, Position: 1}},
				{Task: "c", State: TaskRunning, Place: TaskPlace{Kind: PlaceStep, Position: 1}}}, []string{"c"}},
		{"a checker that says it does not merge takes no merge its producer handed on",
			[]PlanTask{{Task: "a", State: TaskPassed, Place: TaskPlace{Kind: PlaceStep, Position: 1}},
				{Task: "c", DoesNotMerge: true, State: TaskRunning, Place: TaskPlace{Kind: PlaceStep, Position: 1}}}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tasks := slices.Clone(tc.tasks)
			if len(tasks) > 1 {
				tasks[1].Needs = []string{"a"}
			}
			stored := mergeRulePlan(tasks, steps)
			if got := stored.MergingTasks(); !slices.Equal(got, tc.want) {
				t.Fatalf("MergingTasks = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestAMergeAPassedProducerHandsOnTravelsToTheLastDependentStillRunning(t *testing.T) {
	t.Parallel()
	passed := TaskPlace{Kind: PlaceStep, Position: 1}
	stored := mergeRulePlan([]PlanTask{
		{Task: "a", State: TaskPassed, Place: passed},
		{Task: "c", Needs: []string{"a"}, State: TaskPassed, Place: passed},
		{Task: "r", Needs: []string{"c"}, State: TaskRunning, Place: passed},
	}, map[string][]string{"a": {"implementer"}, "c": {"tester"}, "r": {"reviewer"}})
	if got := stored.MergingTasks(); !slices.Equal(got, []string{"r"}) {
		t.Fatalf("MergingTasks = %v, want [r]: the implementer's and the tester's steps passed, so the reviewer still running carries the merge", got)
	}
}
