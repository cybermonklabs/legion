package record

import (
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// IssuesOfSeveralTasks reads the plan of each key at its issue's generation: an issue whose plan
// holds two tasks is named, and one whose plan holds one, one with no plan rows and one the record
// does not hold are not.
func TestIssuesOfSeveralTasksNamesTheIssuesWhosePlanHoldsTwoOrMore(t *testing.T) {
	t.Parallel()
	tx := runFixtureTx(t)
	ctx := t.Context()
	put := func(key string, ids ...string) {
		issue := issueFixture(key)
		issue.Generation = 1
		must(t, writeIssue(ctx, tx, NewStore(), issue))
		if len(ids) == 0 {
			return
		}
		v := PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: planAuthor, Source: PlanSourceOwner, GivenBy: planOwner, GivenAt: planGivenAt}
		var tasks []PlanTask
		var steps []PlanStep
		for _, id := range ids {
			tasks = append(tasks, PlanTask{Issue: key, Generation: 1, Task: id, PlanVersion: 1, BlockText: "Do " + id + ".", State: TaskRunning,
				Place: TaskPlace{Kind: PlaceStep, Position: 1}})
			steps = append(steps, PlanStep{Issue: key, Generation: 1, Task: id, Position: 1, Role: "implementer", Type: "implementation",
				AgentKey: id, Agent: claim.Agent("impl-" + id)})
		}
		must(t, NewStore().PutPlan(ctx, tx, v, tasks, steps))
	}
	put("LEGION-220", "a", "b")
	put("LEGION-221", "a")
	put("LEGION-222")

	got, err := NewStore().IssuesOfSeveralTasks(ctx, tx, []string{"LEGION-220", "LEGION-221", "LEGION-222", "LEGION-229"})
	must(t, err)
	if want := []string{"LEGION-220"}; !slices.Equal(got, want) {
		t.Fatalf("the issues of several tasks = %v, want %v", got, want)
	}
}
