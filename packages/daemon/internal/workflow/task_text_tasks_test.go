package workflow

import (
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The texts of task a in the tests of this file: the one its first step is told (seedTasks), and
// the one a later version gives it.
const (
	aWas = "Do a."
	aNow = "Do a. Write its manual too."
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

// twoTasks is a version of the plan twoRunning writes: a with aText, b with bText and bSteps (its
// steps as words), and c with cText.
func twoTasks(t *testing.T, root record.Issue, version int, aText, bText string, bSteps []string, cText string) intake.PlanGiven {
	t.Helper()
	steps, err := plan.ParseSteps(strings.Join(bSteps, " "))
	if err != nil {
		t.Fatalf("the steps %v: %v", bSteps, err)
	}
	return laterVersion(t, root.Key, root.Generation, version,
		plan.Task{ID: "a", Text: aText, Steps: []plan.Step{{Role: "implementer"}, {Role: "reviewer"}}},
		plan.Task{ID: "b", Text: bText, Steps: steps},
		plan.Task{ID: "c", Text: cText, Needs: []string{"a", "b"}, Steps: []plan.Step{{Role: "tester"}}})
}

// bSteps are b's steps as twoRunning writes them.
var bSteps = []string{"planner", "implementer:b"}

// retextA applies version of the plan twoRunning writes that changes only a's text, to aNow, while
// a and b run, and fails unless Legion takes it.
func retextA(t *testing.T, pool *pgxpool.Pool, engine *Engine, root record.Issue, version int) {
	t.Helper()
	mustTake(t, "the version that changes a's text alone", applyFacts(t, pool, engine)("version-a-text",
		twoTasks(t, root, version, aNow, "Do b.", bSteps, "Do c.")))
}

// holdsText fails unless task holds want as the text of its task's block, a line of its own inside

// tasksIn is each task of stored by its id.
func tasksIn(stored *record.StoredPlan) map[string]record.PlanTask {
	tasks := make(map[string]record.PlanTask, len(stored.Tasks))
	for _, task := range stored.Tasks {
		tasks[task.Task] = task
	}
	return tasks
}
