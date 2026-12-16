package workflow

import (
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// seedTaskPRs gives each of tasks of key its own branch (record.Store.AssignTaskBranch) and its own
// open pull request on that branch, numbered 44 and up in the order given, at the head head-<task>.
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

// completedBy is the completion of the step agent runs on key, of role, naming task as the route
// reads it from the claim's agent (intake.HandoffComplete.Task): with a handoff record of its own,
// the commit head-<task> and verdict, and at no phase entry, which no entry fence judges. A
// tester gives no verdict, so its completion carries none, and its record carries the check states
// serial 0: a test that wants its step decided applies the state at its commit (testedAs).
func completedBy(t *testing.T, key string, role claim.Role, agent claim.Agent, task, verdict string) intake.HandoffComplete {
	t.Helper()
	completion := intake.HandoffComplete{Generation: 1, Issue: key, Role: role, Claim: agentClaim(t, key, agent), Task: task,
		Summary: "done", Verdict: verdict, Commit: "head-" + task, HandoffRecord: string(agent) + "-" + task, HandoffVersion: 1}
	if role == claim.RoleTester {
		completion.Verdict, completion.StatesSerial = "", new(int64(0))
	}
	return completion
}

// mustRefuse fails unless result is a spent refusal with code and message.
func mustRefuse(t *testing.T, what string, result intake.Result, code, message string) {
	t.Helper()
	if result.Duplicate || result.Unspent || result.Refusal == nil || result.Refusal.Code != code || result.Refusal.Message != message {
		t.Fatalf("%s = %+v (refusal %+v), want spent refusal %s %q", what, result, result.Refusal, code, message)
	}
}

// A completion moves the task of its claim's agent's step and no other, whichever task comes first
// in the issue's order. Two tasks of one role: a and b each stand at their implementer's step, of
// the agents implementer and implementer-2, each with its own pull request. With GitHub unread,
// implementer-2's completion waits for b's pull request to reach its commit. That synchronize
// moves b to its review and leaves a implementing, and implementer's completion then moves a.
// Two tasks of two roles: a implements and b tests, of the agents implementer and tester. The
// tester's pass makes b done (it does not merge), and the implementer's completion moves a to its
// review. A completion of an agent that runs no step of the issue, implementer-3, is refused
// HANDOFF_NOT_CURRENT_PHASE in words that say so (intake.NoStepOfPlan) and moves nothing.
//
// Each completion is at no phase entry, so this tests task selection rather than the entry fence.
//
// The fault it catches is a completion that moves the other task (its control: the completion
// moves the plan's first running task in task id order, so implementer-2's completion moves a).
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
		mustTake(t, "implementer-2's unread completion", apply("b-implemented", fact))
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

		mustTake(t, "implementer's completion", apply("a-implemented", completedBy(t, root.Key, claim.RoleImplementer, "implementer", "a", "")))
		assertTask(t, tasksOf(t, pool, engine, root.Key), "a", record.TaskRunning, stepPlace(2))

		mustRefuse(t, "a completion of an agent that runs no step", apply("nobody", completedBy(t, root.Key, claim.RoleImplementer, "implementer-3", "", "")),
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
		apply := applyFacts(t, pool, engine)

		// The tester's completion names the head it tested, a full commit, and the check state
		// Dispatch publishes there passes, so the testing move passes b's step.
		tested := completedBy(t, root.Key, claim.RoleTester, "tester", "b", "")
		tested.Commit = headOne
		testedAs(t, pool, engine, root.Key, headOne, true)
		mustTake(t, "the tester's pass", apply("b-tested", tested))
		tasks := tasksOf(t, pool, engine, root.Key)
		assertTask(t, tasks, "b", record.TaskDone, stepPlace(2))
		assertTask(t, tasks, "a", record.TaskRunning, stepPlace(1))

		mustTake(t, "implementer's completion", apply("a-implemented", completedBy(t, root.Key, claim.RoleImplementer, "implementer", "a", "")))
		assertTask(t, tasksOf(t, pool, engine, root.Key), "a", record.TaskRunning, stepPlace(2))
	})
}
