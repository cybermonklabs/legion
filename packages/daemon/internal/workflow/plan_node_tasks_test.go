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

// nodeTask is the task of a plan node: id, its steps as the plan writes them, whether its work
// merges by itself (Walk.Merges: the one task no task needs), the branch it works on (taskBranch:
// "" for a task that has not started, which takes its branch at its first start) and the ids of
// the tasks it needs, [] for none.
func nodeTask(id string, steps []string, merges bool, branch string, needs ...string) record.PlanRecordTask {
	if needs == nil {
		needs = []string{}
	}
	return record.PlanRecordTask{ID: id, Steps: steps, Needs: &needs, Merges: &merges, Branch: &branch}
}

// seededNode is the plan node of the run of key at generation on version of the owner's plan that
// seedTasks and laterVersion write ("plan-artifact"), holding tasks.
func seededNode(key string, generation uint64, version int, tasks ...record.PlanRecordTask) record.PlanRecord {
	return record.PlanRecord{ID: PlanID(key, generation), Generation: generation, Source: record.PlanSourceOwner,
		PlanDocument: &record.PlanDocument{ArtifactID: "plan-artifact", Version: version}, Tasks: tasks}
}

// The plan node of a run of several tasks holds each task of the plan, in task id order, with its
// steps, the tasks it needs, whether it merges by itself and its branch: Dispatch refuses a need
// that names a task its node does not hold, and the daemon takes that refusal as final for the
// node's row. The one task no task needs merges; the first task to start works on the issue's own
// branch, a task started after it on a branch of its own, and a task that has not started on none.
// At the gate's opening of a plan of two tasks, b needing a, the one node written holds a, on the
// issue's branch, and b, needing a, merging and on no branch. A later version taken after the work
// started, which adds c needing b, writes the node again, whole, holding a, b and c, c merging in
// b's place. At the gate's opening of the plan of tasks a to e, which starts a and then b, two nodes
// hold each of the five with its needs: the node the opening writes after a's start, which names
// a's branch and none of b, and one more once every start is made, which names b's branch too
// (startReady). The node a hand-over's carry writes (WritePlan) of a run of two tasks holds both.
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

		first := seededNode(root.Key, root.Generation, 1, nodeTask("a", []string{"implementer:a"}, false, "legion/LEGION-208"),
			nodeTask("b", []string{"implementer:b"}, true, "", "a"))
		if got := planWrites(t, pool, root.Key); !reflect.DeepEqual(got, []record.PlanRecord{first}) {
			t.Fatalf("the plan nodes of %s at its gate's opening = %+v, want the one node holding a, on the issue's branch, and b, needing a, merging and on no branch: %+v",
				root.Key, got, first)
		}

		mustTake(t, "version 2", applyFacts(t, pool, engine)("version-2", laterVersion(t, root.Key, root.Generation, 2,
			block("a", ""), block("b", "", "a"), block("c", "", "b"))))

		second := seededNode(root.Key, root.Generation, 2, nodeTask("a", []string{"implementer:a"}, false, "legion/LEGION-208"),
			nodeTask("b", []string{"implementer:b"}, false, "", "a"), nodeTask("c", []string{"implementer:c"}, true, "", "b"))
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

		// node is the node of the plan a to e with b on the branch b: e, which no task needs, merges,
		// a took the issue's own branch at its start, the first of the generation, and c, d and e
		// have not started.
		node := func(b string) record.PlanRecord {
			return seededNode(root.Key, root.Generation, 1, nodeTask("a", []string{"implementer:a"}, false, "legion/LEGION-208"),
				nodeTask("b", []string{"tester:b"}, false, b), nodeTask("c", []string{"reviewer:c"}, false, "", "b"),
				nodeTask("d", []string{"tester:d"}, false, "", "a", "c"), nodeTask("e", []string{"implementer:e"}, true, "", "d"))
		}
		// The opening's node is written after a's start and before b's, so it names no branch of b.
		// b's start, after it, gives b a branch of its own, and startReady writes one more node once
		// every start is made, which names it.
		want := []record.PlanRecord{node(""), node("legion/LEGION-208.b")}
		if got := planWrites(t, pool, root.Key); !reflect.DeepEqual(got, want) {
			t.Fatalf("the plan nodes of %s at its gate's opening = %+v, want the opening's and the one naming b's branch, each holding a to e with their needs: %+v",
				root.Key, got, want)
		}
	})

	// An open Dispatch child holds the first start of the one task of a plan of one
	// (unboundChildrenHold) that a version taken once the work is under way starts (afterVersion's
	// startReady, holdFirstStep). The held start gives the task its branch (startTaskCopy), as an
	// unheld one does, so the node is written there, naming it, and a waiting issue of another
	// project reads a's branch from the hold on. The return out of awaiting_children gives a no
	// branch, and the newest node still names it once a runs.
	t.Run("a first start held for an open child, then started", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Admitted)
		seedTasks(t, pool, root.Key, root.Generation,
			planTask{id: "a", steps: []string{"implementer:a"}, agents: []claim.Agent{"impl-a"}, state: record.TaskWaiting})
		seedMirrorChild(t, pool, cwChild, "todo", root.Key)

		onTask(t, pool, engine, root.Key, "a", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
			return engine.startReady(ctx, tx, s.issue, s.plan, "", "the owner gave version 2 of the plan")
		})

		if waiting := issueOf(t, pool, engine, root.Key); waiting.Phase != phase.AwaitingChildren || waiting.ChildrenWait == nil ||
			waiting.ChildrenWait.Start != phase.Implementing {
			t.Fatalf("%s after the ready start stands in %s holding %+v, want awaiting_children holding a's start of implementing", root.Key, waiting.Phase, waiting.ChildrenWait)
		}
		node := seededNode(root.Key, root.Generation, 1, nodeTask("a", []string{"implementer:a"}, true, "legion/LEGION-208"))
		if got := planWrites(t, pool, root.Key); !reflect.DeepEqual(got, []record.PlanRecord{node}) {
			t.Fatalf("the plan nodes of %s while a's first start is held = %+v, want the one naming a's branch: %+v", root.Key, got, node)
		}

		returnsFromChildren(t, pool, engine, root.Key)

		assertTask(t, tasksOf(t, pool, engine, root.Key), "a", record.TaskRunning, stepPlace(1))
		if got := planWrites(t, pool, root.Key); len(got) == 0 || !reflect.DeepEqual(got[len(got)-1], node) {
			t.Fatalf("the plan nodes of %s once a runs = %+v, want the newest naming a's branch: %+v", root.Key, got, node)
		}
	})

	// A hand-over's carry re-admits an orphan at a new generation in the phase it ran in, so its
	// run never leaves admitted and its node is written at the carry (WritePlan). a, seeded running
	// with no branch on its row, works on the issue's own branch (record.PlanTask.BranchOf).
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

		want := seededNode(root.Key, root.Generation, 1, nodeTask("a", []string{"implementer:a"}, false, "legion/LEGION-208"),
			nodeTask("b", []string{"implementer:b"}, true, "", "a"))
		if got := planWrites(t, pool, root.Key); !reflect.DeepEqual(got, []record.PlanRecord{want}) {
			t.Fatalf("the plan nodes of the carried %s = %+v, want the one node holding a, on the issue's branch, and b, needing a, merging and on no branch: %+v",
				root.Key, got, want)
		}
	})
}
