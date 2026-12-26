package workflow

import (
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestACoreMovePastATasksLastStepStartsTheTasksItMadeReady(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		pool    func(*testing.T) *pgxpool.Pool
		attests bool
		passed  record.TaskState
	}{
		{name: "a run of the earlier rule", pool: migratedPool, passed: record.TaskDone},
		{name: "a run of task attestation", pool: attestationPool, attests: true, passed: record.TaskPassed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, engine := tc.pool(t), returnEngine()
			root := stepRoot(t, pool, phase.Implementing)
			seedTasks(t, pool, root.Key, root.Generation,
				planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"implementer"}, state: record.TaskRunning, place: stepPlace(1)},
				planTask{id: "d", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-2"}, needs: []string{"a"}, state: record.TaskWaiting})
			seedRecord(t, pool, func(tx pgx.Tx) error {
				records := record.NewStore()
				if tc.attests {
					if err := records.MarkRunStarted(t.Context(), tx, root.Key, root.Generation, root.Key, stepClock, true); err != nil {
						return err
					}
				}
				return records.DeletePullRequest(t.Context(), tx, root.Repo, 42)
			})
			if tc.attests {
				assertAttestationRun(t, pool, root.Key, root.Generation)
			}
			seedTaskPRs(t, pool, root.Key, "a")
			seedRunAt(t, pool, root.Key, root.Generation, record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: 1},
				agentClaim(t, root.Key, "implementer"), record.RunEntry{Entry: 1, Task: "implement a"}, stepClock, true)

			implemented := completedBy(t, root.Key, claim.RoleImplementer, "implementer", "a", "")
			implemented.Entry = 1
			mustTake(t, "a's implementer's completion", complete(t, pool, engine, "a-implemented", implemented))

			tasks := tasksOf(t, pool, engine, root.Key)
			assertTask(t, tasks, "a", tc.passed, stepPlace(1))
			assertTask(t, tasks, "d", record.TaskRunning, stepPlace(1))
			if got := startClaims(t, pool, root.Key, claim.RoleImplementer); !slices.Contains(got, agentClaim(t, root.Key, "implementer-2")) {
				t.Fatalf("the implementer's starts of %s name the claims %v, want one of d's agent implementer-2", root.Key, got)
			}
			writes := stepWrites(t, pool, root.Key)
			ended := slices.IndexFunc(writes, func(w record.StepRecord) bool { return w.Task == "a" && isEnd(w) })
			started := slices.IndexFunc(writes, func(w record.StepRecord) bool { return w.Task == "d" && isStart(w) })
			if ended < 0 || *writes[ended].Result != string(ResultPassed) || started < ended {
				t.Fatalf("the step records of %s = %+v, want a's run ended passed before d's step started", root.Key, writes)
			}
			var ordinal int64
			err := pool.QueryRow(t.Context(), `select coalesce((payload->>'startOrdinal')::bigint, 0) from outbox
				where issue = $1 and kind = $2 and payload->>'id' = $3 and payload ? 'started_at'`,
				root.Key, record.OutboxKindStepRecord, writes[started].ID).Scan(&ordinal)
			if err != nil || ordinal != 1 {
				t.Fatalf("the first persisted projection of d's run holds ordinal %d, error %v; want 1", ordinal, err)
			}
		})
	}
}
