package workflow

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/pods"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func twoRoleKeyIssue(t *testing.T) (record.Issue, *record.StoredPlan) {
	t.Helper()
	a, b := roundSteps("a", 1), roundSteps("b", 2)
	a[1].AgentKey, a[1].Agent = "k", "tester"
	b[2].AgentKey, b[2].Agent = "k", "tester"
	stored := &record.StoredPlan{
		Tasks: []record.PlanTask{
			{Task: "a", State: record.TaskRunning, Place: stepPlace(3), Branch: "legion/" + roundKey + ".a"},
			{Task: "b", State: record.TaskDone, Place: stepPlace(3), Branch: "legion/" + roundKey + ".b"},
			{Task: "c", Needs: []string{"a", "b"}, State: record.TaskWaiting},
		},
		Steps: map[string][]record.PlanStep{"a": a, "b": b, "c": roundSteps("c", 3)},
	}
	at, hold := issuePhaseOfTasks(walksOf(roundKey, stored))
	issue := record.Issue{Key: roundKey, Project: "legion", Phase: at, Hold: hold, Generation: 1}
	issue.Running = record.RunningOf(record.PhaseCopy{Phase: at, Hold: hold}, true, []pods.RunningRow{{Task: "a", Kind: record.PlaceStep, Position: 3, Role: "reviewer",
		Agent: "reviewer", At: 3}})
	return issue, stored
}
