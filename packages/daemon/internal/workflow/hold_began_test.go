package workflow

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

// The engine's move into held keeps when the hold began (record.Hold.Since), the time the slots
// reading dates a held holder's `stopped` by: the engine's own clock at the failure that held the
// phase. A second report of the same dead claim finds the issue held already and writes nothing,
// so the hold keeps the moment it began. A hold written by hand, as an earlier release's daemon
// wrote every hold, carries no time.
func TestTheMoveIntoHeldKeepsWhenTheHoldBegan(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	ctx := context.Background()
	seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U"}, phase.Implementing)
	seedAt(t, pool, record.Issue{Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Tree: "LEGION-209", Project: "LEGION", Title: "held by hand", Phase: phase.Held, Hold: &record.Hold{From: phase.Implementing},
		Generation: 1, Status: "in_progress", Rank: "V"}, phase.Held)
	began := time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC)
	hold := func(eventID string) {
		t.Helper()
		if _, err := intake.ApplyFact(ctx, testpg.ForProject(pool), "supervise", eventID,
			intake.ClaimFailed{Issue: "LEGION-208", Role: claim.RoleImplementer, Reason: budgetRanOut},
			testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
			t.Fatalf("ApplyFact the implementer's failed claim: %v", err)
		}
	}

	hold("implementer-failed")
	held := storedIssue(t, pool, "LEGION-208")
	if held.Phase != phase.Held || held.Hold == nil || held.Hold.Since == nil || !held.Hold.Since.Equal(began) {
		t.Fatalf("the held issue reads %s with hold %+v, want held from %s with its hold begun at the engine's %s",
			held.Phase, held.Hold, phase.Implementing, began.Format(time.RFC3339))
	}
	hold("implementer-failed-again")
	if again := storedIssue(t, pool, "LEGION-208"); again.Hold == nil || again.Hold.Since == nil || !again.Hold.Since.Equal(began) {
		t.Fatalf("a second report of the dead claim left the hold %+v, want the moment it began kept", again.Hold)
	}
	if byHand := storedIssue(t, pool, "LEGION-209"); byHand.Hold == nil || byHand.Hold.Since != nil {
		t.Fatalf("the hold written by hand reads %+v, want it with no time", byHand.Hold)
	}
}

// Every move of an issue into held from a phase that is not held dates its hold at the engine's
// clock (record.Hold.Since), not the failed claim's alone (above): the owner's stop of a running
// task (stopTask) and a parent held before its retro for its children (holdBeforeRetro) too. A
// later hold of an issue whose earlier hold ended reads its own beginning, never the ended
// hold's, and a write that keeps a held issue held, the stop of the task of an issue a failed
// claim holds, keeps the moment its hold began.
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
	// implementerFailed is the failed claim of root's implementer, which holds it from implementing.
	implementerFailed := func(t *testing.T, pool *pgxpool.Pool, engine *Engine, root record.Issue) {
		t.Helper()
		applyFacts(t, pool, engine)("implementer-failed", intake.ClaimFailed{Issue: root.Key, Role: claim.RoleImplementer, Reason: budgetRanOut})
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
