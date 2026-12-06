package workflow

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The sign-off mark follows the owner's latest sign-off across later steps and a held retro.
// Unsigned re-entry into merging and later merger starts must not receive it.
func TestTheMoveIntoMergingMarksOnlyTheMergerStartAfterTheOwnersSignOff(t *testing.T) {
	t.Parallel()
	retroDone := intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleImplementer,
		Claim: "implement-claim", Summary: "retro done", Commit: "head"}
	ratedRetroDone := retroDone
	ratedRetroDone.PlanRating = &record.PlanRating{Rating: 3, Reason: "The plan held no tester."}
	mergerStart := func(t *testing.T, pool *pgxpool.Pool, key, what string) record.SuperviseRequest {
		t.Helper()
		starts := roleStartsOf(t, pool, key, claim.RoleMerger)
		if len(starts) != 1 {
			t.Fatalf("%s: the outbox holds the merger's starts %+v, want one", what, starts)
		}
		if start := starts[0]; start.Phase != phase.Merging || start.Task == "" {
			t.Fatalf("%s: the merger's start = %+v, want a start of merging with its task", what, start)
		}
		return starts[0]
	}
	// Equal start times would hide a new acceptance after a merge, so the clock advances past
	// PostgreSQL's microsecond precision between starts.
	tickingEngine := func() *Engine {
		engine := returnEngine()
		tick := stepClock
		engine.cfg.Clock = func() time.Time {
			tick = tick.Add(time.Second)
			return tick
		}
		return engine
	}
	// Enter accepting through the engine: a phase seeded at accepting has no known start time.
	signedOffIntoMerging := func(t *testing.T) (*pgxpool.Pool, *Engine) {
		t.Helper()
		pool := migratedPool(t)
		root := stepRoot(t, pool, phase.Reviewing)
		seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: claim.RoleImplementer, Claim: "implement-claim"})
		engine := tickingEngine()
		move(t, pool, engine, root.Key, TriggerReviewApproved, record.TaskPlace{}, record.PhaseRow{})
		assertPhase(t, pool, phase.Accepting)
		applyRefusingNothing(t, pool, engine, rootsSignOff(t, pool, engine, root.Key))
		assertPhase(t, pool, phase.Retro)
		outboxRan(t, pool)
		applyRefusingNothing(t, pool, engine, retroDone)
		assertPhase(t, pool, phase.Merging)
		return pool, engine
	}
	signedOffBeforeItsReview := func(t *testing.T) (*pgxpool.Pool, *Engine) {
		t.Helper()
		pool := migratedPool(t)
		engine := tickingEngine()
		root := stepRoot(t, pool, phase.Admitted)
		seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "acceptance:owner", "reviewer")
		move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
		reportsHandoff(t, pool, engine, root.Key, claim.RoleImplementer, 3)
		move(t, pool, engine, root.Key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
		assertWalksAt(t, pool, engine, root.Key, phase.Accepting, record.TaskPlace{Kind: record.PlaceStep, Position: 2})
		applyRefusingNothing(t, pool, engine, rootsSignOff(t, pool, engine, root.Key))
		assertWalksAt(t, pool, engine, root.Key, phase.Reviewing, record.TaskPlace{Kind: record.PlaceStep, Position: 3})
		return pool, engine
	}

	t.Run("today's line: the retro's end after the owner's sign-off marks the merger's start", func(t *testing.T) {
		t.Parallel()
		pool, _ := signedOffIntoMerging(t)
		if start := mergerStart(t, pool, "LEGION-208", "after the sign-off and the retro"); !start.AfterSignOff {
			t.Fatalf("the merger's start after the owner's sign-off = %+v, want it marked afterSignOff", start)
		}
	})

	t.Run("a reviewer after the owner's sign-off: the retro's end marks the merger's start", func(t *testing.T) {
		t.Parallel()
		pool, engine := signedOffBeforeItsReview(t)
		approveReview(t, pool, engine)
		assertWalksAt(t, pool, engine, "LEGION-208", phase.Retro, record.TaskPlace{Kind: record.PlaceRetro})
		outboxRan(t, pool)
		applyRefusingNothing(t, pool, engine, ratedRetroDone)
		assertPhase(t, pool, phase.Merging)
		if start := mergerStart(t, pool, "LEGION-208", "after the sign-off, the review and the retro"); !start.AfterSignOff {
			t.Fatalf("the merger's start of `implementer acceptance:owner reviewer`: afterSignOff = %t, want true; start = %+v", start.AfterSignOff, start)
		}
	})

	t.Run("a retro held for a child after the owner's sign-off and released: its end marks the merger's start", func(t *testing.T) {
		t.Parallel()
		pool, engine := signedOffBeforeItsReview(t)
		stepChild(t, pool, heldParentChild, phase.Implementing, nil)
		approveReview(t, pool, engine)
		if held := issueOf(t, pool, engine, "LEGION-208"); !record.HeldForChildren(held) {
			t.Fatalf("LEGION-208 after the review's approval stands in %s with hold %+v, want held before its retro for %s", held.Phase, held.Hold, heldParentChild)
		}
		childLeavesDone(t, pool, engine)
		assertWalksAt(t, pool, engine, "LEGION-208", phase.Retro, record.TaskPlace{Kind: record.PlaceRetro})
		outboxRan(t, pool)
		applyRefusingNothing(t, pool, engine, ratedRetroDone)
		assertPhase(t, pool, phase.Merging)
		if start := mergerStart(t, pool, "LEGION-208", "after the sign-off and the released retro"); !start.AfterSignOff {
			t.Fatalf("the merger's start after a retro held for a child and released: afterSignOff = %t, want true; start = %+v", start.AfterSignOff, start)
		}
	})

	t.Run("a new sign-off after a move back out of merging marks the next merger's start again", func(t *testing.T) {
		t.Parallel()
		pool, engine := signedOffIntoMerging(t)
		outboxRan(t, pool)
		applyRefusingNothing(t, pool, engine, intake.BackwardMove{Issue: "LEGION-208", Requester: claim.RoleMerger, To: phase.Reviewing,
			Reason: "the review missed a finding"})
		assertPhase(t, pool, phase.Reviewing)
		move(t, pool, engine, "LEGION-208", TriggerReviewApproved, record.TaskPlace{}, record.PhaseRow{})
		assertPhase(t, pool, phase.Accepting)
		applyRefusingNothing(t, pool, engine, rootsSignOff(t, pool, engine, "LEGION-208"))
		assertPhase(t, pool, phase.Retro)
		outboxRan(t, pool)
		again := retroDone
		again.Summary = "retro done again"
		applyRefusingNothing(t, pool, engine, again)
		assertPhase(t, pool, phase.Merging)
		if start := mergerStart(t, pool, "LEGION-208", "after the move back and a new sign-off"); !start.AfterSignOff {
			t.Fatalf("the merger's start after a move back to the review and a new sign-off = %+v, want it marked afterSignOff", start)
		}
	})

	t.Run("a plan with no owner's acceptance marks nothing", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Admitted)
		seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "reviewer")
		move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
		move(t, pool, engine, root.Key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
		move(t, pool, engine, root.Key, TriggerReviewApproved, record.TaskPlace{}, record.PhaseRow{})
		assertPhase(t, pool, phase.Retro)
		outboxRan(t, pool)
		applyRefusingNothing(t, pool, engine, ratedRetroDone)
		assertPhase(t, pool, phase.Merging)
		if start := mergerStart(t, pool, root.Key, "a plan of implementer and reviewer"); start.AfterSignOff {
			t.Fatalf("the merger's start of a plan with no owner's acceptance: afterSignOff = %t, want false; start = %+v", start.AfterSignOff, start)
		}
	})

	t.Run("the retro's next end after a move back out of merging marks nothing", func(t *testing.T) {
		t.Parallel()
		pool, engine := signedOffIntoMerging(t)
		outboxRan(t, pool)
		applyRefusingNothing(t, pool, engine, intake.BackwardMove{Issue: "LEGION-208", Requester: claim.RoleMerger, To: phase.Retro,
			Reason: "the retro missed a finding"})
		assertPhase(t, pool, phase.Retro)
		outboxRan(t, pool)
		again := retroDone
		again.Summary = "retro done again"
		applyRefusingNothing(t, pool, engine, again)
		assertPhase(t, pool, phase.Merging)
		if start := mergerStart(t, pool, "LEGION-208", "after the move back and the retro again"); start.AfterSignOff {
			t.Fatalf("the merger's start after a retro a move back out of merging raised: afterSignOff = %t, want false; start = %+v", start.AfterSignOff, start)
		}
	})

	t.Run("the retry of a merge held for its failed merger marks nothing", func(t *testing.T) {
		t.Parallel()
		pool, engine := signedOffIntoMerging(t)
		outboxRan(t, pool)
		holdFrom(t, pool, "LEGION-208", phase.Merging)
		applyRefusingNothing(t, pool, engine, intake.RetryOrEscalate{Issue: "LEGION-208", Decision: intake.RetryDecision,
			Reason: "the merger failed"})
		assertPhase(t, pool, phase.Merging)
		start := mergerStart(t, pool, "LEGION-208", "after the held merge's retry")
		if !start.ResendEntry || start.AfterSignOff {
			t.Fatalf("the merger's start the held merge's retry wrote = %+v, want the entry sent again and no afterSignOff", start)
		}
	})

	t.Run("a CI settlement's wake of the released merger marks nothing", func(t *testing.T) {
		t.Parallel()
		rig := newWakeRig(t)
		setWakeIssuePhase(t, rig.pool, phase.Merging)
		seedReleasedClaim(t, rig.pool, claim.RoleMerger, "session-merger")
		rig.apply("settled", settlement("head1", "build"))
		if start := oneWakeOf(t, rig.pool, "LEGION-208", claim.RoleMerger, pods.WakeChecks, "head1"); start.AfterSignOff {
			t.Fatalf("the merger's wake on a CI settlement = %+v, want no afterSignOff", start)
		}
	})
}
