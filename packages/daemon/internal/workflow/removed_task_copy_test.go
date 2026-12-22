package workflow

import (
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func requireNoTaskCopyRemovals(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	var count int
	if err := pool.QueryRow(t.Context(), `select count(*) from outbox where kind = $1`, string(record.OutboxKindTaskCopyRemove)).Scan(&count); err != nil || count != 0 {
		t.Fatalf("queued task copy removals = %d (%v), want none", count, err)
	}
}

func TestARemovedTaskCanBeReaddedOnItsFixedBranchWithoutRemovingAWorkingCopy(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Testing)
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "b", steps: []string{"implementer:b"}, agents: []claim.Agent{"impl-b"}, state: record.TaskStopped},
		planTask{id: "k", steps: []string{"tester:k"}, agents: []claim.Agent{"test-k"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "z", steps: []string{"reviewer:z"}, agents: []claim.Agent{"rev-z"}, needs: []string{"b", "k"}, state: record.TaskWaiting})
	seedTaskBranch(t, pool, root.Key, "k", "legion/LEGION-208.k")
	apply := applyFacts(t, pool, engine)
	kBlock := keyed(t, "k", "", []string{"tester:k"})

	mustTake(t, "remove unused b", apply("version-2", laterVersion(t, root.Key, root.Generation, 2,
		kBlock, keyed(t, "z", "", []string{"reviewer:z"}, "k"))))
	if tasks := tasksOf(t, pool, engine, root.Key); len(tasks) != 2 || tasks["k"].Task != "k" || tasks["z"].Task != "z" {
		t.Fatalf("tasks after removal = %+v, want k and z", tasks)
	}
	readd := laterVersion(t, root.Key, root.Generation, 3,
		keyed(t, "b", "", []string{"implementer:b"}), kBlock, keyed(t, "z", "", []string{"reviewer:z"}, "b", "k"))
	const branch = "legion/LEGION-208.b"
	readd.Readded = map[string]intake.PlanRefRead{branch: {}}
	mustTake(t, "re-add b", apply("version-3", readd))
	if again := tasksOf(t, pool, engine, root.Key)["b"]; again.State != record.TaskRunning || again.Branch != branch {
		t.Fatalf("task b added back = %+v, want it running on %s", again, branch)
	}
	requireNoTaskCopyRemovals(t, pool)
}

func TestAPlanOfOneTaskQueuesNoRemovalOfAWorkingCopy(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Implementing)
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "x", steps: []string{"implementer:x"}, agents: []claim.Agent{"impl-x"}, state: record.TaskStopped})
	apply := applyFacts(t, pool, engine)
	mustTake(t, "replace unused x", apply("version-2", laterVersion(t, root.Key, root.Generation, 2, keyed(t, "y", "", []string{"implementer:y", "tester:y"}))))
	if tasks := tasksOf(t, pool, engine, root.Key); len(tasks) != 1 || tasks["y"].Task != "y" || tasks["y"].Branch != "" {
		t.Fatalf("tasks after replacement = %+v, want only y with no branch assigned yet", tasks)
	}
	requireNoTaskCopyRemovals(t, pool)
}
