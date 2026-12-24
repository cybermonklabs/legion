package workflow

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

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
