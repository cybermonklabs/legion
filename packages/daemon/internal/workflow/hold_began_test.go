package workflow

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A repeat failure report leaves a stored failed-claim hold at its original time.
func TestARepeatedFailureKeepsTheStoredHoldTime(t *testing.T) {
	t.Parallel()
	engine := returnEngine()
	pool, root := implementingRoot(t, engine)
	heldByFailure(t, pool, engine, root.Key, claim.RoleImplementer, "")
	began := engine.now()
	if held := storedIssue(t, pool, root.Key); held.Phase != phase.Held || held.Hold == nil ||
		held.Hold.From != phase.Implementing || held.Hold.Since == nil || !held.Hold.Since.Equal(began) {
		t.Fatalf("premise: %s stands in %s with hold %+v, want held from implementing since %s", root.Key, held.Phase, held.Hold, began)
	}

	clockReads(engine, began.Add(time.Hour))
	mustTake(t, "the report of the failed implementer", applyFactsRaw(t, pool, engine)("implementer-failed-again",
		intake.ClaimFailed{Issue: root.Key, Role: claim.RoleImplementer, Reason: budgetRanOut}))
	if again := storedIssue(t, pool, root.Key); again.Phase != phase.Held || again.Hold == nil ||
		again.Hold.From != phase.Implementing || again.Hold.Since == nil || !again.Hold.Since.Equal(began) {
		t.Fatalf("the repeat report left %s in %s with hold %+v, want held from implementing since %s", root.Key, again.Phase, again.Hold, began)
	}
}

// A worker's failure does not hold its task. The owner's stop records when the hold began,
// and a later failure report leaves that time alone.
func TestTheMoveIntoHeldKeepsWhenTheHoldBegan(t *testing.T) {
	t.Parallel()
	engine := testEngine(config.DesignGateRootIssues, nil)
	pool, root := implementingRoot(t, engine)
	began := engine.now()
	apply := applyFacts(t, pool, engine)
	failure := intake.ClaimFailed{Issue: root.Key, Role: claim.RoleImplementer, Reason: budgetRanOut}

	mustTake(t, "the implementer's failure", apply("implementer-failed", failure))
	if after := storedIssue(t, pool, root.Key); after.Phase != phase.Implementing || after.Hold != nil {
		t.Fatalf("the failure left %s in %s with hold %+v, want implementing with no hold", root.Key, after.Phase, after.Hold)
	}
	mustTake(t, "the owner's stop", apply("stop", ownersStop(t, root, "a")))
	if held := storedIssue(t, pool, root.Key); held.Phase != phase.Held || held.Hold == nil ||
		held.Hold.From != phase.Implementing || held.Hold.Reason != record.HoldTaskStopped ||
		held.Hold.Since == nil || !held.Hold.Since.Equal(began) {
		t.Fatalf("the stop left %s in %s with hold %+v, want held by the stop from implementing since %s", root.Key, held.Phase, held.Hold, began)
	}

	clockReads(engine, began.Add(time.Hour))
	mustTake(t, "the repeat failure report", apply("implementer-failed-again", failure))
	if again := storedIssue(t, pool, root.Key); again.Phase != phase.Held || again.Hold == nil ||
		again.Hold.From != phase.Implementing || again.Hold.Reason != record.HoldTaskStopped ||
		again.Hold.Since == nil || !again.Hold.Since.Equal(began) {
		t.Fatalf("the repeat report left %s in %s with hold %+v, want held by the stop from implementing since %s", root.Key, again.Phase, again.Hold, began)
	}
}

func TestAStoredHoldWithoutAStartTimeReadsWithoutOne(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	const untimed = "LEGION-209"
	seedAt(t, pool, record.Issue{Key: untimed, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Tree: untimed, Project: "LEGION", Title: "held by hand", Phase: phase.Held, Hold: &record.Hold{From: phase.Implementing},
		Generation: 1, Status: "in_progress", Rank: "V"}, phase.Held)
	if byHand := storedIssue(t, pool, untimed); byHand.Hold == nil || byHand.Hold.Since != nil {
		t.Fatalf("the hold recorded without a start time reads %+v, want it with no time", byHand.Hold)
	}
}

// Every move of an issue into held from a phase that is not held dates its hold at the engine's
// clock (record.Hold.Since). That includes the owner's stop of a running task (stopTask) and a
// parent held before its retro for its children (holdBeforeRetro). A new hold records its own
// start time. Stopping the task of an issue with a stored failed-claim hold (heldByFailure)
// keeps the existing hold's start time.
func TestEveryMoveIntoHeldKeepsWhenItsHoldBegan(t *testing.T) {
	t.Parallel()
	// later is a moment after stepClock, the clock of the engines below, where a case reads two.
	later := stepClock.Add(time.Hour)
	// heldSince fails unless key stands held for reason with its hold begun at want; why is the
	// step the test reads it after.
	heldSince := func(t *testing.T, pool *pgxpool.Pool, key string, reason record.HoldReason, want time.Time, why string) {
		t.Helper()
		held := storedIssue(t, pool, key)
		if held.Phase != phase.Held || held.Hold == nil || held.Hold.Reason != reason || held.Hold.Since == nil || !held.Hold.Since.Equal(want) {
			t.Fatalf("%s %s reads %s with hold %+v, want held (reason %q) with its hold begun at %s",
				key, why, held.Phase, held.Hold, reason, want.Format(time.RFC3339))
		}
	}
	// implementing is LEGION-208 walking `implementer tester reviewer`, standing in implementing
	// at step 1, and the engine that moved it there.
	implementing := func(t *testing.T) (*pgxpool.Pool, *Engine, record.Issue) {
		t.Helper()
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Admitted)
		seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "tester", "reviewer")
		move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
		return pool, engine, root
	}
	// stop is the owner's stop_task of root's task a.
	stop := func(t *testing.T, pool *pgxpool.Pool, engine *Engine, root record.Issue) {
		t.Helper()
		if result := applyFacts(t, pool, engine)("stop", ownersStop(t, root, "a")); result.Refusal != nil {
			t.Fatalf("the owner's stop was refused: %+v", result.Refusal)
		}
	}
	// implementerFailed seeds a failed-claim hold from implementing at the engine's clock.
	implementerFailed := func(t *testing.T, pool *pgxpool.Pool, engine *Engine, root record.Issue) {
		t.Helper()
		heldByFailure(t, pool, engine, root.Key, claim.RoleImplementer, "")
		heldSince(t, pool, root.Key, "", stepClock, "after its implementer's failed claim")
	}

	t.Run("the owner's stop of a running task", func(t *testing.T) {
		pool, engine, root := implementing(t)
		stop(t, pool, engine, root)
		heldSince(t, pool, root.Key, record.HoldTaskStopped, stepClock, "after its owner's stop")
	})

	t.Run("a parent held before its retro for its children", func(t *testing.T) {
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Admitted)
		seedAt(t, pool, stepChild(t, pool, heldParentChild, phase.Implementing, nil), phase.Implementing)
		reviewingWithoutAcceptance(t, pool, engine, root.Key)
		approvesReviewOf(t, pool, engine, root.Key)
		heldSince(t, pool, root.Key, record.HoldForChildren, stepClock, "after its reviewer's approval")
	})

	t.Run("a later hold reads its own beginning, not an ended hold's", func(t *testing.T) {
		pool, engine, root := implementing(t)
		implementerFailed(t, pool, engine, root)
		if result := applyFacts(t, pool, engine)("retry", intake.RetryOrEscalate{Issue: root.Key, Decision: intake.RetryDecision, Reason: "go on"}); result.Refusal != nil {
			t.Fatalf("the architect's retry was refused: %+v", result.Refusal)
		}
		if released := storedIssue(t, pool, root.Key); released.Phase != phase.Implementing || released.Hold != nil {
			t.Fatalf("%s after the architect's retry reads %s with hold %+v, want it in implementing with no hold", root.Key, released.Phase, released.Hold)
		}
		clockReads(engine, later)
		stop(t, pool, engine, root)
		heldSince(t, pool, root.Key, record.HoldTaskStopped, later, "after its owner's later stop")
	})

	t.Run("the stop of a task a failed claim holds keeps when the hold began", func(t *testing.T) {
		pool, engine, root := implementing(t)
		implementerFailed(t, pool, engine, root)
		clockReads(engine, later)
		stop(t, pool, engine, root)
		heldSince(t, pool, root.Key, record.HoldTaskStopped, stepClock, "after its owner's stop of the held task")
	})
}

// The move of one task that leaves its issue held for another task's hold is a move into held, and
// dates that hold at the engine's clock (record.Hold.Since) as the other moves into held do. With
// task a at its one step, implementing, with its own pull request, and task b at its review, the
// owner's stop of b while a runs holds no issue and dates no hold (stopTask). An hour later a's
// implementation passes: a is done at its last step and no task runs, so the move leaves the issue
// held for b's stop, and its hold began at that move. Task z, needing a and b and not started, is
// the plan's one task that no task needs, as intake requires (record.HoldPlanSinks).
//
// The fault it catches is a move into held that dates no hold, so the hold reads no moment, or the
// moment of an earlier hold that ended (its control: arrive dating only a hold it was given, the
// guard `if hold != nil && standsHeld(written) {`, under which the hold reads no moment).
func TestAMoveThatLeavesTheIssueHeldForAnotherTaskDatesItsHold(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Implementing)
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"implementer"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "b", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"implementer-2", "reviewer"}, state: record.TaskRunning, place: stepPlace(2)},
		planTask{id: "z", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-3"}, needs: []string{"a", "b"}, state: record.TaskWaiting})
	seedTaskPRs(t, pool, root.Key, "a")

	if result := applyFacts(t, pool, engine)("stop", ownersStop(t, root, "b")); result.Refusal != nil {
		t.Fatalf("the owner's stop of b was refused: %+v", result.Refusal)
	}
	assertTask(t, tasksOf(t, pool, engine, root.Key), "b", record.TaskStopped, stepPlace(2))
	if issue := storedIssue(t, pool, root.Key); issue.Phase != phase.Implementing || issue.Hold != nil {
		t.Fatalf("%s after the stop of b stands in %s with hold %+v, want implementing, where a runs, with no hold", root.Key, issue.Phase, issue.Hold)
	}
	var dated int
	if err := pool.QueryRow(t.Context(), "select count(*) from issue_holds where issue = $1", root.Key).Scan(&dated); err != nil || dated != 0 {
		t.Fatalf("the hold times of %s after the stop of b = %d, %v; want none: the stop of one task while another runs dates no hold", root.Key, dated, err)
	}

	moved := stepClock.Add(time.Hour)
	clockReads(engine, moved)
	taskMoves(t, pool, engine, root.Key, "a", TriggerImplementationReady, "")

	tasks := tasksOf(t, pool, engine, root.Key)
	assertTask(t, tasks, "a", record.TaskDone, stepPlace(1))
	assertTask(t, tasks, "b", record.TaskStopped, stepPlace(2))
	held := storedIssue(t, pool, root.Key)
	if held.Phase != phase.Held || held.Hold == nil || held.Hold.From != phase.Reviewing || held.Hold.Reason != record.HoldTaskStopped ||
		held.Hold.Since == nil || !held.Hold.Since.Equal(moved) {
		t.Fatalf("%s after a's implementation passed stands in %s with hold %+v, want held from reviewing for b's stop, its hold begun at the move's %s",
			root.Key, held.Phase, held.Hold, moved.Format(time.RFC3339))
	}
}
