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

// A completion the workflow core takes as the pass of its task's last step starts each task that
// pass made ready (selectAfter), as the engine's own move past a task's last step does
// (transitionReporting, ready): a, one implementer's step, runs with its run open, and d, one
// implementer's step of its own agent that needs a, waits. a's implementer completes through the
// completion route, whose move the core makes: a has passed its steps, done on a run of the
// earlier rule and passed on a run of task attestation, where a passed need counts as done
// (NeedsDone). d then runs at its first step, its start queued under its own agent's claim, and a's
// run ended passed, the end the core named.
//
// The fault it catches is a core move past a task's last step that starts none of the tasks it made
// ready (its control: selectAfter selecting nothing, under which d waits at no act).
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
				// The issue's branch holds a's pull request alone, not the root's #42.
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
		})
	}
}
