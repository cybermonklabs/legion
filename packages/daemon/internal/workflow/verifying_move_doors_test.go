package workflow

import (
	"context"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// verifyingMoveDoors seeds the rows left by a merge: a is done and z, the sole
// merging task, is done at its merge while the issue waits for its close.
func verifyingMoveDoors(t *testing.T) (*pgxpool.Pool, *Engine, string) {
	t.Helper()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Verifying)
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"implementer", "reviewer"}, state: record.TaskDone, place: stepPlace(2)},
		planTask{id: "z", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-2"}, needs: []string{"a"}, state: record.TaskDone, place: record.TaskPlace{Kind: record.PlaceMerge}})
	seedPR(t, pool, record.PullRequest{State: record.PullRequestMerged, Issue: root.Key, Repo: "sjawhar/legion", Number: 42,
		Branch: claim.IssueBranch(root.Key), HeadSHA: "head", MergeSHA: "merge", Failing: []string{}})
	if _, err := pool.Exec(context.Background(), `update issues set issue_state = 'verifying', phase = 'verifying' where key = $1`, root.Key); err != nil {
		t.Fatal(err)
	}
	for _, check := range []struct {
		task string
		want phase.Phase
	}{{"a", phase.Done}, {"z", phase.Verifying}} {
		onTask(t, pool, engine, root.Key, check.task, func(_ context.Context, _ pgx.Tx, s TaskScope) error {
			if got := s.at(); got != check.want {
				return fmt.Errorf("task %s stands in %s, want %s", check.task, got, check.want)
			}
			return nil
		})
	}
	return pool, engine, root.Key
}

func TestVerifyingMoveDoorsBackward(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		requester claim.Role
		returnTo  int
		code      string
	}{
		{"worker", claim.RoleReviewer, 0, "BACKWARD_REFUSED"},
		{"worker with returnTo", claim.RoleReviewer, 1, "BACKWARD_REFUSED"},
		{"architect", claim.RoleArchitect, 0, "TASK_NOT_AT_PHASE"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool, engine, key := verifyingMoveDoors(t)
			fact := intake.BackwardMove{Issue: key, Requester: tc.requester, Task: "a", To: phase.Implementing, ReturnTo: tc.returnTo, Reason: "the work needs another pass"}
			if tc.requester == claim.RoleArchitect {
				fact = rootsMoveBack(t, pool, engine, key, phase.Implementing, fact.Reason)
				fact.Task = "a"
			}
			result := applyFactsRaw(t, pool, engine)("back", fact)
			if result.Refusal == nil || result.Refusal.Code != tc.code {
				t.Fatalf("move of done a = %+v, want %s", result.Refusal, tc.code)
			}
			tasks := tasksOf(t, pool, engine, key)
			assertTask(t, tasks, "a", record.TaskDone, stepPlace(2))
			assertTask(t, tasks, "z", record.TaskDone, record.TaskPlace{Kind: record.PlaceMerge})
		})
	}
	t.Run("running control", func(t *testing.T) {
		pool, engine, _, second := twoReviewerClaims(t, record.TaskRunning)
		result := applyFacts(t, pool, engine)("back", intake.BackwardMove{Issue: "LEGION-208", Requester: claim.RoleReviewer, By: second, Task: "b", To: phase.Implementing, Reason: "the work needs another pass"})
		if result.Refusal != nil {
			t.Fatalf("move of running b was refused: %+v", result.Refusal)
		}
		assertTask(t, tasksOf(t, pool, engine, "LEGION-208"), "b", record.TaskRunning, stepPlace(1))
	})
	t.Run("architect control", func(t *testing.T) {
		pool := migratedPool(t)
		seedAccepting(t, pool)
		engine := testEngine(config.DesignGateRootIssues, nil)
		result := applyFacts(t, pool, engine)("back", rootsMoveBack(t, pool, engine, "LEGION-208", phase.Implementing, "the work needs another pass"))
		if result.Refusal != nil {
			t.Fatalf("architect's move from accepting was refused: %+v", result.Refusal)
		}
		assertPhase(t, pool, phase.Implementing)
	})
}

func TestVerifyingMoveDoorsRetry(t *testing.T) {
	t.Parallel()
	t.Run("done task", func(t *testing.T) {
		pool, engine, key := verifyingMoveDoors(t)
		result := applyFactsRaw(t, pool, engine)("retry", intake.RetryOrEscalate{Issue: key, Task: "a", Decision: intake.RetryDecision, Reason: "try again"})
		if result.Refusal == nil || result.Refusal.Code != "TASK_NOT_AT_PHASE" {
			t.Fatalf("retry of done a = %+v, want TASK_NOT_AT_PHASE", result.Refusal)
		}
		tasks := tasksOf(t, pool, engine, key)
		assertTask(t, tasks, "a", record.TaskDone, stepPlace(2))
		assertTask(t, tasks, "z", record.TaskDone, record.TaskPlace{Kind: record.PlaceMerge})
	})
	t.Run("no task named", func(t *testing.T) {
		pool, engine, key := verifyingMoveDoors(t)
		result := applyFactsRaw(t, pool, engine)("retry", intake.RetryOrEscalate{Issue: key, Decision: intake.RetryDecision, Reason: "try again"})
		if result.Refusal != nil {
			t.Fatalf("retry with no held task = %+v, want a no-op", result.Refusal)
		}
		tasks := tasksOf(t, pool, engine, key)
		assertTask(t, tasks, "a", record.TaskDone, stepPlace(2))
		assertTask(t, tasks, "z", record.TaskDone, record.TaskPlace{Kind: record.PlaceMerge})
	})
	t.Run("held control", func(t *testing.T) {
		pool, engine, _, second := twoReviewerClaims(t, record.TaskHeld)
		result := applyFacts(t, pool, engine)("retry", intake.RetryOrEscalate{Issue: "LEGION-208", Task: "b", Decision: intake.RetryDecision, Claim: second, Reason: "try again"})
		if result.Refusal != nil {
			t.Fatalf("retry of held b was refused: %+v", result.Refusal)
		}
		assertTask(t, tasksOf(t, pool, engine, "LEGION-208"), "b", record.TaskRunning, stepPlace(2))
	})
}

func TestVerifyingMoveDoorsRestart(t *testing.T) {
	t.Parallel()
	t.Run("verifying", func(t *testing.T) {
		pool, engine, key := verifyingMoveDoors(t)
		result := applyFactsRaw(t, pool, engine)("restart", intake.RestartPhase{Issue: key, Role: claim.RoleReviewer, Claim: agentClaim(t, key, "reviewer")})
		if result.Refusal == nil || result.Refusal.Code != "PHASE_NOT_RESTARTED" {
			t.Fatalf("restart of reviewer = %+v, want PHASE_NOT_RESTARTED", result.Refusal)
		}
		tasks := tasksOf(t, pool, engine, key)
		assertTask(t, tasks, "a", record.TaskDone, stepPlace(2))
		assertTask(t, tasks, "z", record.TaskDone, record.TaskPlace{Kind: record.PlaceMerge})
	})
	t.Run("running control", func(t *testing.T) {
		pool, engine, _, second := twoReviewerClaims(t, record.TaskRunning)
		result := applyFacts(t, pool, engine)("restart", intake.RestartPhase{Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: second})
		if result.Refusal != nil {
			t.Fatalf("restart of running b was refused: %+v", result.Refusal)
		}
		assertTask(t, tasksOf(t, pool, engine, "LEGION-208"), "b", record.TaskRunning, stepPlace(2))
		if starts := startsOfTaskStep(t, pool, "LEGION-208", claim.RoleReviewer, "b"); len(starts) == 0 {
			t.Fatal("restart queued no start for b's reviewer")
		}
	})
}
