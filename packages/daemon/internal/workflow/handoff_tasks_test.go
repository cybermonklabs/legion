package workflow

import (
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func seedTaskPRs(t *testing.T, pool *pgxpool.Pool, key string, tasks ...string) {
	t.Helper()
	records := record.NewStore()
	branches := make([]string, len(tasks))
	seedRecord(t, pool, func(tx pgx.Tx) error {
		for i, task := range tasks {
			branch, err := records.AssignTaskBranch(t.Context(), tx, storedTaskID(t, tx, records, key, 1, task))
			if err != nil {
				return err
			}
			branches[i] = branch
		}
		return nil
	})
	for i, task := range tasks {
		seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: key, Repo: "sjawhar/legion", Number: 44 + i,
			Branch: branches[i], HeadSHA: "head-" + task, Failing: []string{}})
	}
}

func completedBy(t *testing.T, key string, role claim.Role, agent claim.Agent, task, verdict string) intake.HandoffComplete {
	t.Helper()
	return intake.HandoffComplete{Generation: 1, Issue: key, Role: role, Claim: agentClaim(t, key, agent), Task: task,
		Summary: "done", Verdict: verdict, Commit: "head-" + task, HandoffRecord: string(agent) + "-" + task, HandoffVersion: 1}
}

func mustRefuse(t *testing.T, what string, result intake.Result, code, message string) {
	t.Helper()
	if result.Duplicate || result.Unspent || result.Refusal == nil || result.Refusal.Code != code || result.Refusal.Message != message {
		t.Fatalf("%s = %+v (refusal %+v), want spent refusal %s %q", what, result, result.Refusal, code, message)
	}
}

func TestTwoCompletionsOfOneRoleAreOfTheirOwnTasks(t *testing.T) {
	t.Parallel()
	t.Run("two tasks of one role", func(t *testing.T) {
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Implementing)
		seedTasks(t, pool, root.Key, root.Generation,
			planTask{id: "a", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"implementer", "reviewer"}, state: record.TaskRunning, place: stepPlace(1)},
			planTask{id: "b", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"implementer-2", "reviewer-2"}, state: record.TaskRunning, place: stepPlace(1)},
			planTask{id: "c", steps: []string{"tester"}, agents: []claim.Agent{"tester"}, needs: []string{"a", "b"}, state: record.TaskWaiting})
		seedRecord(t, pool, func(tx pgx.Tx) error {
			return engine.store.DeletePullRequest(t.Context(), tx, root.Repo, 42)
		})
		seedTaskPRs(t, pool, root.Key, "a", "b")
		apply := applyFacts(t, pool, engine)

		fact := completedBy(t, root.Key, claim.RoleImplementer, "implementer-2", "b", "")
		fact.GitHubUnread = true
		fact.Commit = "head-b-handoff"
		mustTake(t, "implementer-2's unread completion", complete(t, pool, engine, "b-implemented", fact))
		tasks := tasksOf(t, pool, engine, root.Key)
		assertTask(t, tasks, "b", record.TaskRunning, stepPlace(1))
		assertTask(t, tasks, "a", record.TaskRunning, stepPlace(1))

		pr := pullRequestsOf(t, pool, root.Key)[45]
		mustTake(t, "b's pull request reaching its handoff commit", apply("b-synchronized", intake.PullRequestSynchronized{
			Repo: pr.Repo, Number: pr.Number, Branch: pr.Branch, Before: pr.HeadSHA, HeadSHA: fact.Commit, UpdatedAt: stepClock,
		}))
		tasks = tasksOf(t, pool, engine, root.Key)
		assertTask(t, tasks, "b", record.TaskRunning, stepPlace(2))
		assertTask(t, tasks, "a", record.TaskRunning, stepPlace(1))

		mustTake(t, "implementer's completion", complete(t, pool, engine, "a-implemented", completedBy(t, root.Key, claim.RoleImplementer, "implementer", "a", "")))
		assertTask(t, tasksOf(t, pool, engine, root.Key), "a", record.TaskRunning, stepPlace(2))

		mustRefuse(t, "a completion of an agent that runs no step", complete(t, pool, engine, "nobody", completedBy(t, root.Key, claim.RoleImplementer, "implementer-3", "", "")),
			"HANDOFF_NOT_CURRENT_PHASE", "the implementer's agent runs no step of any task of the plan of LEGION-208, so the completion completes no phase; this completion changed nothing")
	})

	t.Run("two tasks of two roles", func(t *testing.T) {
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Implementing)
		seedTasks(t, pool, root.Key, root.Generation,
			planTask{id: "a", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"implementer", "reviewer"}, state: record.TaskRunning, place: stepPlace(1)},
			planTask{id: "b", steps: []string{"implementer", "tester"}, agents: []claim.Agent{"implementer-2", "tester"}, state: record.TaskRunning, place: stepPlace(2)},
			planTask{id: "c", steps: []string{"tester"}, agents: []claim.Agent{"tester-2"}, needs: []string{"a", "b"}, state: record.TaskWaiting})
		seedTaskPRs(t, pool, root.Key, "a", "b")

		mustTake(t, "the tester's pass", complete(t, pool, engine, "b-tested", completedBy(t, root.Key, claim.RoleTester, "tester", "b", "pass")))
		tasks := tasksOf(t, pool, engine, root.Key)
		assertTask(t, tasks, "b", record.TaskDone, stepPlace(2))
		assertTask(t, tasks, "a", record.TaskRunning, stepPlace(1))

		mustTake(t, "implementer's completion", complete(t, pool, engine, "a-implemented", completedBy(t, root.Key, claim.RoleImplementer, "implementer", "a", "")))
		assertTask(t, tasksOf(t, pool, engine, root.Key), "a", record.TaskRunning, stepPlace(2))
	})
}
