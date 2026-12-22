package workflow

import (
	"context"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// nodeTask is the task of a plan node: id, its steps as the plan writes them, the ids of the
// tasks it needs, [] for none, and no attesters, not recorded, the attesters of every task of a run
// of legacy mode, whose completions attest nothing (migratedPool).
func nodeTask(id string, steps []string, needs ...string) record.PlanRecordTask {
	if needs == nil {
		needs = []string{}
	}
	return record.PlanRecordTask{ID: id, Steps: steps, Needs: &needs}
}

// seededNode is the plan node of the run of key at generation on version of the owner's plan that
// seedTasks and laterVersion write ("plan-artifact"), holding tasks.
func seededNode(key string, generation uint64, version int, tasks ...record.PlanRecordTask) record.PlanRecord {
	return record.PlanRecord{ID: PlanID(key, generation), Generation: generation, Source: record.PlanSourceOwner,
		PlanDocument: &record.PlanDocument{ArtifactID: "plan-artifact", Version: version}, Tasks: tasks}
}

// The plan node of a run of several tasks holds each task of the plan, in task id order, with its
// steps and the tasks it needs: Dispatch refuses a need that names a task its node does not hold,
// and the daemon takes that refusal as final for the node's row. At the gate's opening of a plan
// of two tasks, b needing a, the one node written holds a and b, b needing a. A later version taken
// after the work started, which adds c needing b, writes the node again, whole, holding a, b and c.
// At the gate's opening of the plan of tasks a to e, which starts a and b, the one node holds each
// of the five with its needs. The node a hand-over's carry writes (WritePlan) of a run of two tasks
// holds both.
//
// The fault it catches is a node that names one task of a plan of several, so a need of another
// task names a task the node does not hold (its control: planNode filling in the first walk alone,
// `for i, w := range walks[:1]`, under which each node holds a alone and empty tasks after it).
func TestThePlanNodeHoldsEachTask(t *testing.T) {
	t.Parallel()
	t.Run("two tasks, b needing a, and a later version", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Admitted)
		seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
		seedTasks(t, pool, root.Key, root.Generation,
			planTask{id: "a", steps: []string{"implementer:a"}, agents: []claim.Agent{"impl-a"}, state: record.TaskWaiting},
			planTask{id: "b", steps: []string{"implementer:b"}, agents: []claim.Agent{"impl-b"}, needs: []string{"a"}, state: record.TaskWaiting})

		firstStep(t, pool, engine, root.Key)

		first := seededNode(root.Key, root.Generation, 1, nodeTask("a", []string{"implementer:a"}), nodeTask("b", []string{"implementer:b"}, "a"))
		if got := planWrites(t, pool, root.Key); !reflect.DeepEqual(got, []record.PlanRecord{first}) {
			t.Fatalf("the plan nodes of %s at its gate's opening = %+v, want the one node holding a and b, b needing a: %+v", root.Key, got, first)
		}

		mustTake(t, "version 2", applyFacts(t, pool, engine)("version-2", laterVersion(t, root.Key, root.Generation, 2,
			block("a", ""), block("b", "", "a"), keyed(t, "c", "", []string{"implementer:c", "tester:ct"}, "b"))))

		second := seededNode(root.Key, root.Generation, 2, nodeTask("a", []string{"implementer:a"}), nodeTask("b", []string{"implementer:b"}, "a"),
			nodeTask("c", []string{"implementer:c", "tester:ct"}, "b"))
		if got := planWrites(t, pool, root.Key); !reflect.DeepEqual(got, []record.PlanRecord{first, second}) {
			t.Fatalf("the plan nodes of %s after version 2 = %+v, want the first and then %+v, whole", root.Key, got, second)
		}
	})

	t.Run("the plan of tasks a to e", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Admitted)
		seedRolesAToE(t, pool, root)

		firstStep(t, pool, engine, root.Key)

		want := seededNode(root.Key, root.Generation, 1, nodeTask("a", []string{"implementer:a"}), nodeTask("b", []string{"tester:b"}),
			nodeTask("c", []string{"reviewer:c"}, "b"), nodeTask("d", []string{"tester:d"}, "a", "c"), nodeTask("e", []string{"implementer:e"}, "d"))
		if got := planWrites(t, pool, root.Key); !reflect.DeepEqual(got, []record.PlanRecord{want}) {
			t.Fatalf("the plan nodes of %s at its gate's opening = %+v, want the one node holding a to e with their needs: %+v", root.Key, got, want)
		}
	})

	// A hand-over's carry re-admits an orphan at a new generation in the phase it ran in, so its
	// run never leaves admitted and its node is written at the carry (WritePlan).
	t.Run("a carried run of two tasks", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Implementing)
		seedTasks(t, pool, root.Key, root.Generation,
			planTask{id: "a", steps: []string{"implementer:a"}, agents: []claim.Agent{"impl-a"}, state: record.TaskRunning, place: stepPlace(1)},
			planTask{id: "b", steps: []string{"implementer:b"}, agents: []claim.Agent{"impl-b"}, needs: []string{"a"}, state: record.TaskWaiting})

		onStored(t, pool, engine, root.Key, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
			return engine.WritePlan(ctx, tx, issue)
		})

		want := seededNode(root.Key, root.Generation, 1, nodeTask("a", []string{"implementer:a"}), nodeTask("b", []string{"implementer:b"}, "a"))
		if got := planWrites(t, pool, root.Key); !reflect.DeepEqual(got, []record.PlanRecord{want}) {
			t.Fatalf("the plan nodes of the carried %s = %+v, want the one node holding a and b, b needing a: %+v", root.Key, got, want)
		}
	})
}
