package workflow

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// copyRemovals is each row of the outbox that removes the working copy of a removed task
// (record.TaskCopyRemove), in the order it was queued.
func copyRemovals(t *testing.T, pool *pgxpool.Pool) []record.TaskCopyRemove {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select payload from outbox where kind = $1 order by id`, string(record.OutboxKindTaskCopyRemove))
	var payloads [][]byte
	if err == nil {
		payloads, err = pgx.CollectRows(rows, pgx.RowTo[[]byte])
	}
	if err != nil {
		t.Fatalf("read the rows that remove a task's working copy: %v", err)
	}
	removals := make([]record.TaskCopyRemove, len(payloads))
	for i, payload := range payloads {
		if err := json.Unmarshal(payload, &removals[i]); err != nil {
			t.Fatalf("decode a row that removes a task's working copy: %v", err)
		}
	}
	return removals
}

// Task z needs the others so the stored plan has one task that merges. Task a's copy
// serves the issue itself and must survive removal of a. Task b was stopped before its
// first step, so the plan can re-add it and reuse its branch after its old copy is removed.
func TestARemovedTaskQueuesTheRemovalOfItsWorkingCopy(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Testing)
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer:a"}, agents: []claim.Agent{"impl-a"}, state: record.TaskStopped, place: stepPlace(1)},
		planTask{id: "b", steps: []string{"reviewer:b"}, agents: []claim.Agent{"rev-b"}, state: record.TaskStopped},
		planTask{id: "k", steps: []string{"tester:k"}, agents: []claim.Agent{"test-k"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "w", steps: []string{"implementer:w"}, agents: []claim.Agent{"impl-w"}, state: record.TaskWaiting},
		planTask{id: "z", steps: []string{"reviewer:z"}, agents: []claim.Agent{"rev-z"}, needs: []string{"a", "b", "k", "w"}, state: record.TaskWaiting})
	for _, task := range []struct{ id, branch string }{{"a", "legion/LEGION-208"}, {"b", "legion/LEGION-208.b"}, {"k", "legion/LEGION-208.k"}} {
		seedTaskBranch(t, pool, root.Key, task.id, task.branch)
		if _, err := pool.Exec(t.Context(), `insert into plan_branches (issue, generation, branch) values ($1, $2, $3)`,
			root.Key, int64(root.Generation), task.branch); err != nil {
			t.Fatalf("record that the generation gave %s: %v", task.branch, err)
		}
	}
	apply := applyFacts(t, pool, engine)
	kBlock, zBlock := keyed(t, "k", "", []string{"tester:k"}), keyed(t, "z", "", []string{"reviewer:z"}, "k")

	mustTake(t, "version 2", apply("version-2", laterVersion(t, root.Key, root.Generation, 2, kBlock, zBlock)))
	want := []record.TaskCopyRemove{{Task: "b", Branch: "legion/LEGION-208.b"}}
	if removals := copyRemovals(t, pool); !reflect.DeepEqual(removals, want) {
		t.Fatalf("the rows that remove a task's working copy after version 2 removed a, b and w = %+v, want the one %+v", removals, want)
	}
	if tasks := tasksOf(t, pool, engine, root.Key); len(tasks) != 2 {
		t.Fatalf("the tasks of %s after version 2 = %+v, want k and z", root.Key, tasks)
	}

	mustTake(t, "version 3", apply("version-3", laterVersion(t, root.Key, root.Generation, 3,
		keyed(t, "b", "", []string{"reviewer:b"}), kBlock, keyed(t, "z", "", []string{"reviewer:z"}, "b", "k"))))
	if again := tasksOf(t, pool, engine, root.Key)["b"]; again.State != record.TaskRunning || again.Branch != "legion/LEGION-208.b" {
		t.Fatalf("task b added back = %+v, want it running on legion/LEGION-208.b", again)
	}
	if removals := copyRemovals(t, pool); !reflect.DeepEqual(removals, want) {
		t.Fatalf("the rows that remove a task's working copy after version 3 added b back = %+v, want version 2's one %+v alone", removals, want)
	}
}

// This fixture gives the named task x the issue branch to check a legacy assignment.
func TestAPlanOfOneTaskQueuesNoRemovalOfAWorkingCopy(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Implementing)
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "x", steps: []string{"implementer:x"}, agents: []claim.Agent{"impl-x"}, state: record.TaskRunning, place: stepPlace(1)})
	seedTaskBranch(t, pool, root.Key, "x", "legion/LEGION-208")
	apply := applyFacts(t, pool, engine)
	if result := apply("stop-x", ownersStop(t, root, "x")); result.Refusal != nil {
		t.Fatalf("the owner's stop of x was refused: %+v", result.Refusal)
	}

	mustTake(t, "version 2", apply("version-2", laterVersion(t, root.Key, root.Generation, 2, keyed(t, "y", "", []string{"implementer:y", "tester:y"}))))
	if _, ok := tasksOf(t, pool, engine, root.Key)["x"]; ok {
		t.Fatalf("the plan of %s holds x after version 2 replaced it", root.Key)
	}
	if removals := copyRemovals(t, pool); len(removals) != 0 {
		t.Fatalf("the rows that remove a task's working copy after version 2 replaced the one task x = %+v, want none", removals)
	}
}
