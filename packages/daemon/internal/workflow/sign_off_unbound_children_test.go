package workflow

import (
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// signOffChildren is the two kinds of open Dispatch child of LEGION-208 the sign-off tests read: one
// filed and never released, and one released into the parent's tree, which runs.
var signOffChildren = []struct {
	name string
	open func(*testing.T, *pgxpool.Pool)
}{
	{name: "a child filed and never released", open: func(t *testing.T, pool *pgxpool.Pool) {
		mirrorChild(t, pool, "LEGION-209", "LEGION-208", "backlog", 1)
	}},
	{name: "a child released into the workflow", open: func(t *testing.T, pool *pgxpool.Pool) {
		stepChild(t, pool, "LEGION-209", phase.Implementing, nil)
		mirrorChild(t, pool, "LEGION-209", "LEGION-208", "in_progress", 1)
	}},
}

// An open Dispatch child binds no task of its parent (unboundChildrenHold), so in a plan of several
// tasks it holds no owner's sign-off of one of them: the sign-off of a is taken and a moves on to
// its tester, whichever kind of child is open, while b implements beside it.
func TestAnOpenChildHoldsNoSignOffInAPlanOfSeveralTasks(t *testing.T) {
	t.Parallel()
	for _, child := range signOffChildren {
		t.Run(child.name, func(t *testing.T) {
			pool := migratedPool(t)
			engine := returnEngine()
			root := stepRoot(t, pool, phase.Implementing)
			seedTasks(t, pool, root.Key, root.Generation,
				planTask{id: "a", steps: []string{"implementer", "acceptance:owner", "tester"}, agents: []claim.Agent{"implementer", "", "tester"},
					state: record.TaskRunning, place: stepPlace(2)},
				planTask{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-2"}, state: record.TaskRunning, place: stepPlace(1)})
			child.open(t, pool)

			signOff := rootsSignOff(t, pool, engine, root.Key)
			signOff.Task = "a"
			mustTake(t, "the sign-off of a", applyFacts(t, pool, engine)("sign-off-a", signOff))
			tasks := tasksOf(t, pool, engine, root.Key)
			assertTask(t, tasks, "a", record.TaskRunning, stepPlace(3))
			assertTask(t, tasks, "b", record.TaskRunning, stepPlace(1))
		})
	}
}

// The plan of one task keeps its wait at the sign-off: the open child can be work of that task, so
// it refuses the sign-off, with SIGNOFF_CHILD_OPEN while it was never released and
// SIGNOFF_CHILD_IN_WORKFLOW once it runs, and the task stays at its acceptance.
func TestAnOpenChildHoldsTheSignOffOfAPlanOfOneTask(t *testing.T) {
	t.Parallel()
	for i, code := range []string{signOffChildOpen, signOffChildInWorkflow} {
		child := signOffChildren[i]
		t.Run(child.name, func(t *testing.T) {
			pool := migratedPool(t)
			engine := returnEngine()
			root := stepRoot(t, pool, phase.Accepting)
			seedTasks(t, pool, root.Key, root.Generation,
				planTask{id: "a", steps: []string{"implementer", "acceptance:owner", "tester"}, agents: []claim.Agent{"implementer", "", "tester"},
					state: record.TaskRunning, place: stepPlace(2)})
			child.open(t, pool)

			result := applyFacts(t, pool, engine)("sign-off", rootsSignOff(t, pool, engine, root.Key))
			if refusalCode(result) != code {
				t.Fatalf("the sign-off of the one task with %s = %+v, want %s", child.name, result.Refusal, code)
			}
			assertTask(t, tasksOf(t, pool, engine, root.Key), "a", record.TaskRunning, stepPlace(2))
		})
	}
}
