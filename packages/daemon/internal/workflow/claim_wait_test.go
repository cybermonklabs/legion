package workflow

import (
	"bytes"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// namedTasks starts the first step of LEGION-208 whose plan holds tasks, each `role` steps with no
// key, waiting, their agents named by record.NameAgents (seedKeyed): the first agent of each role
// is named for the role and each later agent of that role has no name, so the steps of one role in
// two tasks run on the role's one claim (claim.NewToken).
func namedTasks(t *testing.T, tasks ...keyedTask) (*pgxpool.Pool, *Engine, record.Issue, *bytes.Buffer) {
	t.Helper()
	pool := migratedPool(t)
	engine, logged := waitEngine()
	root := stepRoot(t, pool, phase.Admitted)
	seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
	seedKeyed(t, pool, root.Key, root.Generation, tasks...)
	firstStep(t, pool, engine, root.Key)
	return pool, engine, root, logged
}

// A claim does one act at a time, whatever names its agents: tasks a and b are each `implementer
// reviewer`, so a's implementer is named for the role and b's has no name, and both run on the
// implementer's one claim. At the first step a's implementer starts, and b's waits for that claim
// with nothing of it started, the log naming the claim and a's step it runs behind. a's step passes:
// in that transaction b's implementer starts on the freed claim (the settle's hand-on).
//
// The fault it catches is two acts on one claim at once where one agent has no name (its control:
// waitForAgent and handOn keyed by the agent's name, returning at once for an agent with no name,
// under which b's implementer starts at the first step beside a's).
func TestAStepOfARolesSecondAgentWaitsForTheRolesOneClaim(t *testing.T) {
	t.Parallel()
	pool, engine, root, logged := namedTasks(t,
		keyedTask{id: "a", steps: []string{"implementer", "reviewer"}, state: record.TaskWaiting},
		keyedTask{id: "b", steps: []string{"implementer", "reviewer"}, state: record.TaskWaiting})

	if starts := roleStartsOf(t, pool, root.Key, claim.RoleImplementer); len(starts) != 1 {
		t.Fatalf("the implementer's starts of %s = %+v, want one: a's step runs on the implementer's claim, and b's waits for it", root.Key, starts)
	}
	tasks := tasksOf(t, pool, engine, root.Key)
	assertWaits(t, tasks, "a", stepPlace(1), record.StepWaitNone)
	assertWaits(t, tasks, "b", stepPlace(1), record.StepWaitAgent)
	assertNothingStarted(t, pool, root.Key, "b", stepPlace(1))
	if line := logged.String(); !strings.Contains(line, `msg="workflow: a step waits for its agent"`) || !strings.Contains(line, "task=b") ||
		!strings.Contains(line, "claim=implementer") || !strings.Contains(line, `runs="a 1"`) {
		t.Fatalf("the log of the first step = %q, want the line of a step that waits: task b, the implementer's claim, which runs a 1", line)
	}

	taskMoves(t, pool, engine, root.Key, "a", TriggerImplementationReady, "")

	tasks = tasksOf(t, pool, engine, root.Key)
	assertWaits(t, tasks, "a", stepPlace(2), record.StepWaitNone)
	assertWaits(t, tasks, "b", stepPlace(1), record.StepWaitNone)
	assertStartOf(t, newestStart(t, pool, root.Key, claim.RoleImplementer), "b")
	assertActs(t, pool, root.Key, claim.RoleImplementer, "a step 1", "b step 1")
	assertActs(t, pool, root.Key, claim.RoleReviewer, "a step 2")
}

// A retro runs on the claim of its task's implementer, so it waits while a step of another task
// runs on that claim, and runs beside a step of another role: tasks a and b are each `implementer
// reviewer`, a's agents named for their roles and b's with none. a's implementer passes and b's
// starts; a's review passes, and a's retro waits for the implementer's claim, which b's step runs
// on, with nothing of it started. b's implementer passes: b's review starts on the reviewer's claim,
// and a's retro starts beside it on the freed implementer's claim. b's review passes: b's retro
// waits for a's; a's retro ends and b's starts.
//
// The fault it catches is a retro that starts on a claim another task's step runs on, where that
// step's agent has no name (its control: waitForAgent keyed by the agent's name, returning at once
// for an agent with no name, under which b's implementer starts at the first step beside a's, and a's
// retro starts while b's step runs).
func TestARetroWaitsForItsClaimAndRunsBesideAStepOfAnotherRole(t *testing.T) {
	t.Parallel()
	pool, engine, root, _ := namedTasks(t,
		keyedTask{id: "a", steps: []string{"implementer", "reviewer"}, state: record.TaskWaiting},
		keyedTask{id: "b", steps: []string{"implementer", "reviewer"}, state: record.TaskWaiting})
	assertWaits(t, tasksOf(t, pool, engine, root.Key), "b", stepPlace(1), record.StepWaitAgent)

	taskMoves(t, pool, engine, root.Key, "a", TriggerImplementationReady, "")
	taskMoves(t, pool, engine, root.Key, "a", TriggerReviewApproved, "")

	tasks := tasksOf(t, pool, engine, root.Key)
	assertWaits(t, tasks, "a", atRetro, record.StepWaitAgent)
	assertWaits(t, tasks, "b", stepPlace(1), record.StepWaitNone)
	assertNothingStarted(t, pool, root.Key, "a", atRetro)

	taskMoves(t, pool, engine, root.Key, "b", TriggerImplementationReady, "")

	tasks = tasksOf(t, pool, engine, root.Key)
	assertWaits(t, tasks, "a", atRetro, record.StepWaitNone)
	assertWaits(t, tasks, "b", stepPlace(2), record.StepWaitNone)
	assertActs(t, pool, root.Key, claim.RoleImplementer, "a step 1", "b step 1", "a retro 0")
	assertActs(t, pool, root.Key, claim.RoleReviewer, "a step 2", "b step 2")

	taskMoves(t, pool, engine, root.Key, "b", TriggerReviewApproved, "")
	assertWaits(t, tasksOf(t, pool, engine, root.Key), "b", atRetro, record.StepWaitAgent)
	assertNothingStarted(t, pool, root.Key, "b", atRetro)

	taskMoves(t, pool, engine, root.Key, "a", TriggerRetroCompleted, "")

	tasks = tasksOf(t, pool, engine, root.Key)
	assertWaits(t, tasks, "a", atMerge, record.StepWaitNone)
	assertWaits(t, tasks, "b", atRetro, record.StepWaitNone)
	assertActs(t, pool, root.Key, claim.RoleImplementer, "a step 1", "b step 1", "a retro 0", "b retro 0")
}

// The owner's acceptance runs on the issue's own architect's claim, no worker's: it never waits,
// and it holds no worker's claim. Tasks a and b are each `implementer acceptance:owner`, a's
// implementer named for the role and b's with none: b's implementer waits for the implementer's
// claim at the first step. a's implementer passes: a's acceptance starts, and in that transaction
// b's implementer starts on the freed claim. b's implementer passes: b's acceptance starts beside
// a's, waiting for nothing.
//
// The fault it catches is the rule keyed by the agent's name, returning at once for an agent with
// no name, which reads the owner's step and the role's second agent alike (its control: that
// keying, under which b's implementer starts at the first step beside a's).
func TestTheOwnersAcceptanceNeverWaitsAndHoldsNoWorkersClaim(t *testing.T) {
	t.Parallel()
	pool, engine, root, _ := namedTasks(t,
		keyedTask{id: "a", steps: []string{"implementer", "acceptance:owner"}, state: record.TaskWaiting},
		keyedTask{id: "b", steps: []string{"implementer", "acceptance:owner"}, state: record.TaskWaiting})
	tasks := tasksOf(t, pool, engine, root.Key)
	assertWaits(t, tasks, "a", stepPlace(1), record.StepWaitNone)
	assertWaits(t, tasks, "b", stepPlace(1), record.StepWaitAgent)

	taskMoves(t, pool, engine, root.Key, "a", TriggerImplementationReady, "")

	tasks = tasksOf(t, pool, engine, root.Key)
	assertWaits(t, tasks, "a", stepPlace(2), record.StepWaitNone)
	assertWaits(t, tasks, "b", stepPlace(1), record.StepWaitNone)
	assertActs(t, pool, root.Key, claim.RoleImplementer, "a step 1", "b step 1")

	taskMoves(t, pool, engine, root.Key, "b", TriggerImplementationReady, "")

	tasks = tasksOf(t, pool, engine, root.Key)
	assertWaits(t, tasks, "a", stepPlace(2), record.StepWaitNone)
	assertWaits(t, tasks, "b", stepPlace(2), record.StepWaitNone)
	var accepting []string
	for _, write := range stepWrites(t, pool, root.Key) {
		if isStart(write) && write.Kind == record.PlaceStep && write.Step == 2 {
			accepting = append(accepting, write.Task)
		}
	}
	if !slices.Equal(accepting, []string{"a", "b"}) {
		t.Fatalf("the acceptances started on %s are of the tasks %q, want a's and b's, each at once", root.Key, accepting)
	}
}

// A plan of one task starts each act on its claim at once: task a, `implementer reviewer`, its
// agents named for their roles, starts its implementer, then its review, its retro on the
// implementer's claim its own step ran on, and its merge, none of them waiting.
//
// It is the twin of the rows above on a plan of one task, the outcome each of them reaches once its
// claim is free: no act of another task holds a claim of a plan of one task, so the rule keyed by an
// agent's name and the rule keyed by its claim both pass it, and it fails only under a rule that
// holds an act of such a plan at all.
func TestAPlanOfOneTaskStartsEachActOnItsClaimAtOnce(t *testing.T) {
	t.Parallel()
	pool, engine, root, _ := namedTasks(t,
		keyedTask{id: "a", steps: []string{"implementer", "reviewer"}, state: record.TaskWaiting})
	assertWaits(t, tasksOf(t, pool, engine, root.Key), "a", stepPlace(1), record.StepWaitNone)

	taskMoves(t, pool, engine, root.Key, "a", TriggerImplementationReady, "")
	assertWaits(t, tasksOf(t, pool, engine, root.Key), "a", stepPlace(2), record.StepWaitNone)

	taskMoves(t, pool, engine, root.Key, "a", TriggerReviewApproved, "")
	assertWaits(t, tasksOf(t, pool, engine, root.Key), "a", atRetro, record.StepWaitNone)

	taskMoves(t, pool, engine, root.Key, "a", TriggerRetroCompleted, "")
	assertWaits(t, tasksOf(t, pool, engine, root.Key), "a", atMerge, record.StepWaitNone)

	assertActs(t, pool, root.Key, claim.RoleImplementer, "a step 1", "a retro 0")
	assertActs(t, pool, root.Key, claim.RoleReviewer, "a step 2")
	assertActs(t, pool, root.Key, claim.RoleMerger, "a merge 0")
}
