package workflow

import (
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// twoRunning starts the plan of root, standing at admitted with its admission slot, of three
// tasks, each step its own agent's: a, `implementer reviewer`, and b, `planner implementer:b`,
// need nothing, and c, `tester`, needs both, so c is the task that merges. The first step starts a
// at its implementer's step and b at its planner's, each told its own text, "Do a." and "Do b.",
// and c waits. a and b run at steps of two roles, so each has a phases row of its own.
func twoRunning(t *testing.T, pool *pgxpool.Pool, engine *Engine, root record.Issue) {
	t.Helper()
	seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"implementer", "reviewer"}, state: record.TaskWaiting},
		planTask{id: "b", steps: []string{"planner", "implementer:b"}, agents: []claim.Agent{"planner", "impl-b"}, state: record.TaskWaiting},
		planTask{id: "c", steps: []string{"tester"}, agents: []claim.Agent{"tester"}, needs: []string{"a", "b"}, state: record.TaskWaiting})
	firstStep(t, pool, engine, root.Key)
	tasks := tasksOf(t, pool, engine, root.Key)
	assertTask(t, tasks, "a", record.TaskRunning, stepPlace(1))
	assertTask(t, tasks, "b", record.TaskRunning, stepPlace(1))
	assertTask(t, tasks, "c", record.TaskWaiting, record.TaskPlace{})
}

// tasksIn is each task of stored by its id.
func tasksIn(stored *record.StoredPlan) map[string]record.PlanTask {
	tasks := make(map[string]record.PlanTask, len(stored.Tasks))
	for _, task := range stored.Tasks {
		tasks[task.Task] = task
	}
	return tasks
}
