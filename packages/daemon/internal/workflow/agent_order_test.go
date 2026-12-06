package workflow

import (
	"fmt"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// assertActs checks the started acts in order. A role uses its ordinary claim even when the
// task's steps share a plan key. The empty role checks both worker roles in the shared-key case.
func assertActs(t *testing.T, pool *pgxpool.Pool, key string, role claim.Role, want ...string) {
	t.Helper()
	var got []string
	for _, write := range stepWrites(t, pool, key) {
		if !isStart(write) || (role != "" && write.Role != string(role)) ||
			(role == "" && write.Role != string(claim.RoleImplementer) && write.Role != string(claim.RoleReviewer)) {
			continue
		}
		if token := string(agentClaim(t, key, claim.Agent(write.Role))); write.Agent != token {
			t.Fatalf("started act %+v names agent %q, want the role's claim %q", write, write.Agent, token)
		}
		got = append(got, fmt.Sprintf("%s %s %d", write.Task, write.Kind, write.Step))
	}
	if !slices.Equal(got, want) {
		t.Fatalf("the acts of %s under role %q = %q, want %q", key, role, got, want)
	}
}

// xAndYOnK starts two independent tasks that merge. X's first step runs on k;
// y's first step waits for k.
func xAndYOnK(t *testing.T, xSteps ...string) (*pgxpool.Pool, *Engine, record.Issue) {
	t.Helper()
	pool := migratedPool(t)
	engine, _ := waitEngine()
	root := stepRoot(t, pool, phase.Admitted)
	seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
	seedKeyed(t, pool, root.Key, root.Generation,
		keyedTask{id: "x", steps: xSteps, state: record.TaskWaiting},
		keyedTask{id: "y", steps: []string{"implementer:k"}, state: record.TaskWaiting})
	firstStep(t, pool, engine, root.Key)
	tasks := tasksOf(t, pool, engine, root.Key)
	assertWaits(t, tasks, "x", stepPlace(1), record.StepWaitNone)
	assertWaits(t, tasks, "y", stepPlace(1), record.StepWaitAgent)
	return pool, engine, root
}

// When x moves to the owner's acceptance, y starts on the freed agent in the same settle.
// Without the settle's hand-on, y keeps waiting even though no act holds k.
func TestAnAgentFreedByATaskWithNoNextActGoesToItsWaiterAtTheSettle(t *testing.T) {
	t.Parallel()
	pool, engine, root := xAndYOnK(t, "implementer:k", "acceptance:owner")

	taskMoves(t, pool, engine, root.Key, "x", TriggerImplementationReady, "")

	tasks := tasksOf(t, pool, engine, root.Key)
	assertTask(t, tasks, "x", record.TaskRunning, stepPlace(2))
	assertWaits(t, tasks, "y", stepPlace(1), record.StepWaitNone)
	assertActs(t, pool, root.Key, claim.RoleImplementer, "x step 1", "y step 1")
}

// X's retro runs on k before y's waiting step. When x's retro ends, y's step starts;
// y's own retro follows it. The rule of the longest waiter alone would start y's step
// before x's retro.
func TestTheRetroOfXRunsBeforeTheStepOfYInSessionK(t *testing.T) {
	t.Parallel()
	pool, engine, root := xAndYOnK(t, "implementer:k")

	taskMoves(t, pool, engine, root.Key, "x", TriggerImplementationReady, "")
	tasks := tasksOf(t, pool, engine, root.Key)
	assertWaits(t, tasks, "x", atRetro, record.StepWaitNone)
	assertWaits(t, tasks, "y", stepPlace(1), record.StepWaitAgent)
	assertNothingStarted(t, pool, root.Key, "y", stepPlace(1))
	assertActs(t, pool, root.Key, claim.RoleImplementer, "x step 1", "x retro 0")

	taskMoves(t, pool, engine, root.Key, "x", TriggerRetroCompleted, "")
	tasks = tasksOf(t, pool, engine, root.Key)
	assertWaits(t, tasks, "x", atMerge, record.StepWaitNone)
	assertWaits(t, tasks, "y", stepPlace(1), record.StepWaitNone)
	assertActs(t, pool, root.Key, "merger", "x merge 0")
	assertActs(t, pool, root.Key, claim.RoleImplementer, "x step 1", "x retro 0", "y step 1")

	taskMoves(t, pool, engine, root.Key, "y", TriggerImplementationReady, "")
	assertActs(t, pool, root.Key, claim.RoleImplementer, "x step 1", "x retro 0", "y step 1", "y retro 0")
}

// X's review passes while y's step runs on k, so x's retro waits. When y's step
// ends, y's retro starts, then x's. Skipping the busy-agent check for retros starts
// x's retro while y's step runs; using the longest wait alone starts it before y's retro.
func TestARetroWaitsWhileItsAgentRunsAStepOfAnotherTask(t *testing.T) {
	t.Parallel()
	pool, engine, root := xAndYOnK(t, "implementer:k", "reviewer")

	taskMoves(t, pool, engine, root.Key, "x", TriggerImplementationReady, "")
	assertWaits(t, tasksOf(t, pool, engine, root.Key), "y", stepPlace(1), record.StepWaitNone)
	taskMoves(t, pool, engine, root.Key, "x", TriggerReviewApproved, "")
	assertWaits(t, tasksOf(t, pool, engine, root.Key), "x", atRetro, record.StepWaitAgent)
	assertNothingStarted(t, pool, root.Key, "x", atRetro)
	assertActs(t, pool, root.Key, claim.RoleImplementer, "x step 1", "y step 1")

	taskMoves(t, pool, engine, root.Key, "y", TriggerImplementationReady, "")
	assertWaits(t, tasksOf(t, pool, engine, root.Key), "x", atRetro, record.StepWaitAgent)
	assertActs(t, pool, root.Key, claim.RoleImplementer, "x step 1", "y step 1", "y retro 0")

	taskMoves(t, pool, engine, root.Key, "y", TriggerRetroCompleted, "")
	assertWaits(t, tasksOf(t, pool, engine, root.Key), "x", atRetro, record.StepWaitNone)
	assertActs(t, pool, root.Key, claim.RoleImplementer, "x step 1", "y step 1", "y retro 0", "x retro 0")
}

// Both tasks reach their merges, but b starts only when GitHub's merge of a ends a's run. The
// tasks' agents are named as record.NameAgents names them, a's implementer for the role and b's
// with none, so both retros run on the implementer's one claim: a's retro runs, and b's waits for
// that claim. a's retro ends: a's merge starts, and b's retro starts on the freed claim. b's retro
// ends: b's merge waits for the merger's claim, which a's merge runs on, until GitHub's merge of a.
func TestTwoMergesOfOneIssueAreOneAtATime(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine, _ := waitEngine()
	root := stepRoot(t, pool, phase.Retro)
	seedMergingPairOf(t, pool, root, [2]claim.Agent{"implementer", ""}, atRetro, atRetro, false)
	since := stepClock
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return record.NewStore().SetStepWait(t.Context(), tx, root.Key, root.Generation, "b", record.StepWaitAgent, &since)
	})

	completeTaskAct(t, pool, engine, root.Key, "a", TriggerRetroCompleted)
	tasks := tasksOf(t, pool, engine, root.Key)
	assertWaits(t, tasks, "a", atMerge, record.StepWaitNone)
	assertWaits(t, tasks, "b", atRetro, record.StepWaitNone)
	completeTaskAct(t, pool, engine, root.Key, "b", TriggerRetroCompleted)
	tasks = tasksOf(t, pool, engine, root.Key)
	assertWaits(t, tasks, "a", atMerge, record.StepWaitNone)
	assertWaits(t, tasks, "b", atMerge, record.StepWaitAgent)
	assertNothingStarted(t, pool, root.Key, "b", atMerge)
	assertActs(t, pool, root.Key, "merger", "a merge 0")

	mustTake(t, "merge a's pull request", applyFacts(t, pool, engine)("merged-a",
		intake.PullRequestMerged{Repo: root.GitHubRepo, Number: 42, MergeSHA: "merge-a"}))
	tasks = tasksOf(t, pool, engine, root.Key)
	assertTask(t, tasks, "a", record.TaskDone, atMerge)
	assertWaits(t, tasks, "b", atMerge, record.StepWaitNone)
	assertActs(t, pool, root.Key, "merger", "a merge 0", "b merge 0")
}

// X's review waits behind y's implementation. After y's retro, x can run its review,
// return twice, and run its own retro. Giving any next act the retro's exemption would
// start x's review ahead of y's waiting step.
func TestAReturningTaskDoesNotHoldItsAgentFromAWaiter(t *testing.T) {
	t.Parallel()
	pool, engine, root := xAndYOnK(t, "implementer:k", "reviewer:k")

	taskMoves(t, pool, engine, root.Key, "x", TriggerImplementationReady, "")
	tasks := tasksOf(t, pool, engine, root.Key)
	assertWaits(t, tasks, "x", stepPlace(2), record.StepWaitAgent)
	assertWaits(t, tasks, "y", stepPlace(1), record.StepWaitNone)
	assertActs(t, pool, root.Key, "", "x step 1", "y step 1")

	taskMoves(t, pool, engine, root.Key, "y", TriggerImplementationReady, "")
	assertWaits(t, tasksOf(t, pool, engine, root.Key), "y", atRetro, record.StepWaitNone)
	taskMoves(t, pool, engine, root.Key, "y", TriggerRetroCompleted, "")
	assertWaits(t, tasksOf(t, pool, engine, root.Key), "x", stepPlace(2), record.StepWaitNone)
	assertActs(t, pool, root.Key, "", "x step 1", "y step 1", "y retro 0", "x step 2")

	for range 2 {
		taskMoves(t, pool, engine, root.Key, "x", TriggerReviewRejected, changesBody)
		taskMoves(t, pool, engine, root.Key, "x", TriggerImplementationReady, "")
	}
	taskMoves(t, pool, engine, root.Key, "x", TriggerReviewApproved, "")
	assertActs(t, pool, root.Key, "", "x step 1", "y step 1", "y retro 0", "x step 2", "x step 1", "x step 2", "x step 1", "x step 2", "x retro 0")
}
