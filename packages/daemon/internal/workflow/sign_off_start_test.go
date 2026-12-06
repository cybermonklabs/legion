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

// The sign-off mark follows the owner's latest sign-off across later steps and a held parent,
// on both supported lines. Unsigned re-entry and later merger starts must not receive it.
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
	// Move the clock between actual steps so a later acceptance is newer than the last merge,
	// without making the engine's reads of one step return different times.
	controlledEngine := func() (*Engine, *checkClock) {
		engine := returnEngine()
		clock := &checkClock{now: stepClock}
		engine.cfg.Clock = clock.Now
		return engine, clock
	}
	// Enter accepting through the engine: a phase seeded at accepting has no known start time.
	signedOffIntoMerging := func(t *testing.T) (*pgxpool.Pool, *Engine, *checkClock) {
		t.Helper()
		pool := migratedPool(t)
		root := stepRoot(t, pool, phase.Reviewing)
		seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: claim.RoleImplementer, Claim: "implement-claim"})
		engine, clock := controlledEngine()
		move(t, pool, engine, root.Key, TriggerReviewApproved, record.TaskPlace{}, record.PhaseRow{})
		assertPhase(t, pool, phase.Accepting)
		applyRefusingNothing(t, pool, engine, rootsSignOff(t, pool, engine, root.Key))
		assertPhase(t, pool, phase.Retro)
		outboxRan(t, pool)
		clock.now = clock.now.Add(time.Second)
		applyRefusingNothing(t, pool, engine, retroDone)
		assertPhase(t, pool, phase.Merging)
		return pool, engine, clock
	}

	t.Run("today's line: the retro's end after the owner's sign-off marks the merger's start", func(t *testing.T) {
		t.Parallel()
		pool, _, _ := signedOffIntoMerging(t)
		if start := mergerStart(t, pool, "LEGION-208", "after the sign-off and the retro"); !start.AfterSignOff {
			t.Fatalf("the merger's start after the owner's sign-off = %+v, want it marked afterSignOff", start)
		}
	})

	t.Run("a new sign-off after a move back out of merging marks the next merger's start again", func(t *testing.T) {
		t.Parallel()
		pool, engine, clock := signedOffIntoMerging(t)
		outboxRan(t, pool)
		clock.now = clock.now.Add(time.Second)
		applyRefusingNothing(t, pool, engine, intake.BackwardMove{Issue: "LEGION-208", Requester: claim.RoleMerger, To: phase.Reviewing,
			Reason: "the review missed a finding"})
		assertPhase(t, pool, phase.Reviewing)
		move(t, pool, engine, "LEGION-208", TriggerReviewApproved, record.TaskPlace{}, record.PhaseRow{})
		assertPhase(t, pool, phase.Accepting)
		applyRefusingNothing(t, pool, engine, rootsSignOff(t, pool, engine, "LEGION-208"))
		assertPhase(t, pool, phase.Retro)
		outboxRan(t, pool)
		again := retroDone
		clock.now = clock.now.Add(time.Second)
		again.Summary = "retro done again"
		applyRefusingNothing(t, pool, engine, again)
		assertPhase(t, pool, phase.Merging)
		if start := mergerStart(t, pool, "LEGION-208", "after the move back and a new sign-off"); !start.AfterSignOff {
			t.Fatalf("the merger's start after a move back to the review and a new sign-off = %+v, want it marked afterSignOff", start)
		}
	})

	t.Run("the retro's next end after a move back out of merging marks nothing", func(t *testing.T) {
		t.Parallel()
		pool, engine, _ := signedOffIntoMerging(t)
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
		pool, engine, _ := signedOffIntoMerging(t)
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
	for _, line := range retroLines {
		t.Run("plan rows/"+line.name, func(t *testing.T) {
			t.Parallel()
			readyPlan := func(t *testing.T, words ...string) (*pgxpool.Pool, *Engine, *checkClock) {
				t.Helper()
				pool := migratedPool(t)
				engine, clock := controlledEngine()
				root := stepRoot(t, pool, phase.Admitted)
				seedStepsPlan(t, pool, root.Key, root.Generation, words...)
				move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
				if line.oldLine {
					walksTodaysLine(t, pool, root.Key, root.Generation)
				}
				reportsHandoff(t, pool, engine, root.Key, claim.RoleImplementer, 3)
				clock.now = clock.now.Add(time.Second)
				move(t, pool, engine, root.Key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
				return pool, engine, clock
			}
			// The old line must not start the merger before its retro completes; the new line
			// must reach merging without completing the retro beside it.
			finishEntry := func(t *testing.T, pool *pgxpool.Pool, engine *Engine, clock *checkClock, summary string) {
				t.Helper()
				if line.oldLine {
					assertWalksAt(t, pool, engine, "LEGION-208", phase.Retro, record.TaskPlace{Kind: record.PlaceRetro})
					if starts := roleStartsOf(t, pool, "LEGION-208", claim.RoleMerger); len(starts) != 0 {
						t.Fatalf("before the retro's end: merger starts = %+v, want none", starts)
					}
					outboxRan(t, pool)
					done := ratedRetroDone
					done.Claim = claim.Token(treeRoleToken(t, "LEGION-208", claim.RoleImplementer))
					done.Summary = summary
					clock.now = clock.now.Add(time.Second)
					applyRefusingNothing(t, pool, engine, done)
				}
				assertWalksAt(t, pool, engine, "LEGION-208", phase.Merging, record.TaskPlace{Kind: record.PlaceMerge})
			}
			signedOffLast := func(t *testing.T) (*pgxpool.Pool, *Engine, *checkClock) {
				t.Helper()
				pool, engine, clock := readyPlan(t, "implementer", "reviewer", "acceptance:owner")
				clock.now = clock.now.Add(time.Second)
				move(t, pool, engine, "LEGION-208", TriggerReviewApproved, record.TaskPlace{}, record.PhaseRow{})
				assertWalksAt(t, pool, engine, "LEGION-208", phase.Accepting, stepPlace(3))
				outboxRan(t, pool)
				clock.now = clock.now.Add(time.Second)
				applyRefusingNothing(t, pool, engine, rootsSignOff(t, pool, engine, "LEGION-208"))
				finishEntry(t, pool, engine, clock, "retro done")
				if !line.oldLine {
					assertMergerBesideTheRetro(t, pool, "LEGION-208", 1, 0)
				}
				if start := mergerStart(t, pool, "LEGION-208", "acceptance last"); !start.AfterSignOff {
					t.Fatalf("the merger's first start after acceptance last = %+v, want afterSignOff", start)
				}
				return pool, engine, clock
			}
			signedOffBefore := func(t *testing.T, role claim.Role) (*pgxpool.Pool, *Engine, *checkClock) {
				t.Helper()
				pool, engine, clock := readyPlan(t, "implementer", "acceptance:owner", string(role))
				assertWalksAt(t, pool, engine, "LEGION-208", phase.Accepting, stepPlace(2))
				clock.now = clock.now.Add(time.Second)
				applyRefusingNothing(t, pool, engine, rootsSignOff(t, pool, engine, "LEGION-208"))
				at := phase.Reviewing
				if role == claim.RoleTester {
					at = phase.Testing
				}
				assertWalksAt(t, pool, engine, "LEGION-208", at, stepPlace(3))
				outboxRan(t, pool)
				return pool, engine, clock
			}

			t.Run("acceptance last marks the first merger start", func(t *testing.T) {
				t.Parallel()
				signedOffLast(t)
			})
			for _, later := range []struct {
				role    claim.Role
				trigger TriggerKind
			}{
				{claim.RoleReviewer, TriggerReviewApproved},
				{claim.RoleTester, TriggerTesterPassed},
			} {
				for _, held := range []struct {
					name string
					wait bool
				}{{"last step passes", false}, {"held parent is released", true}} {
					t.Run("acceptance before "+string(later.role)+"/"+held.name, func(t *testing.T) {
						t.Parallel()
						pool, engine, clock := signedOffBefore(t, later.role)
						if held.wait {
							stepChild(t, pool, heldParentChild, phase.Implementing, nil)
						}
						clock.now = clock.now.Add(time.Second)
						if later.role == claim.RoleReviewer {
							approveReview(t, pool, engine)
						} else {
							move(t, pool, engine, "LEGION-208", later.trigger, record.TaskPlace{}, record.PhaseRow{})
						}
						if held.wait {
							from := phase.Merging
							if line.oldLine {
								from = phase.Retro
							}
							if parent := issueOf(t, pool, engine, "LEGION-208"); !record.HeldForChildren(parent) || parent.Hold.From != from {
								t.Fatalf("after the last step: %s with hold %+v, want held from %s for %s", parent.Phase, parent.Hold, from, heldParentChild)
							}
							if starts := roleStartsOf(t, pool, "LEGION-208", claim.RoleMerger); len(starts) != 0 {
								t.Fatalf("while the parent is held: merger starts = %+v, want none", starts)
							}
							clock.now = clock.now.Add(time.Second)
							childLeavesDone(t, pool, engine)
						}
						finishEntry(t, pool, engine, clock, "retro done")
						if !line.oldLine {
							assertMergerBesideTheRetro(t, pool, "LEGION-208", 1, 0)
						}
						if start := mergerStart(t, pool, "LEGION-208", "acceptance before "+string(later.role)); !start.AfterSignOff {
							t.Fatalf("the merger's first start after acceptance before %s = %+v, want afterSignOff", later.role, start)
						}
					})
				}
			}

			t.Run("a plan with no owner's acceptance marks nothing", func(t *testing.T) {
				t.Parallel()
				pool, engine, clock := readyPlan(t, "implementer", "reviewer")
				outboxRan(t, pool)
				clock.now = clock.now.Add(time.Second)
				move(t, pool, engine, "LEGION-208", TriggerReviewApproved, record.TaskPlace{}, record.PhaseRow{})
				finishEntry(t, pool, engine, clock, "retro done")
				if !line.oldLine {
					assertMergerBesideTheRetro(t, pool, "LEGION-208", 1, 0)
				}
				if start := mergerStart(t, pool, "LEGION-208", "a plan of implementer and reviewer"); start.AfterSignOff {
					t.Fatalf("the merger's start of a plan with no owner's acceptance: afterSignOff = %t, want false; start = %+v", start.AfterSignOff, start)
				}
			})

			t.Run("unsigned re-entry marks nothing", func(t *testing.T) {
				t.Parallel()
				pool, engine, clock := signedOffBefore(t, claim.RoleReviewer)
				clock.now = clock.now.Add(time.Second)
				approveReview(t, pool, engine)
				finishEntry(t, pool, engine, clock, "retro done")
				if start := mergerStart(t, pool, "LEGION-208", "the first entry"); !start.AfterSignOff {
					t.Fatalf("the merger's first start = %+v, want afterSignOff", start)
				}
				outboxRan(t, pool)
				clock.now = clock.now.Add(time.Second)
				applyRefusingNothing(t, pool, engine, intake.BackwardMove{Issue: "LEGION-208", Requester: claim.RoleMerger, To: phase.Reviewing,
					Reason: "the review missed a finding"})
				assertWalksAt(t, pool, engine, "LEGION-208", phase.Reviewing, stepPlace(3))
				outboxRan(t, pool)
				clock.now = clock.now.Add(time.Second)
				approveReview(t, pool, engine)
				finishEntry(t, pool, engine, clock, "retro done again")
				if start := mergerStart(t, pool, "LEGION-208", "after unsigned re-entry"); start.AfterSignOff {
					t.Fatalf("the merger's start after unsigned re-entry = %+v, want no afterSignOff", start)
				}
			})

			t.Run("a fresh sign-off marks the next merger start again", func(t *testing.T) {
				t.Parallel()
				pool, engine, clock := signedOffLast(t)
				outboxRan(t, pool)
				clock.now = clock.now.Add(time.Second)
				applyRefusingNothing(t, pool, engine, intake.BackwardMove{Issue: "LEGION-208", Requester: claim.RoleMerger, To: phase.Accepting,
					Reason: "the owner must accept the revised work"})
				assertWalksAt(t, pool, engine, "LEGION-208", phase.Accepting, stepPlace(3))
				outboxRan(t, pool)
				clock.now = clock.now.Add(time.Second)
				applyRefusingNothing(t, pool, engine, rootsSignOff(t, pool, engine, "LEGION-208"))
				finishEntry(t, pool, engine, clock, "retro done again")
				if start := mergerStart(t, pool, "LEGION-208", "after a fresh sign-off"); !start.AfterSignOff {
					t.Fatalf("the merger's start after a fresh sign-off = %+v, want afterSignOff", start)
				}
			})

			t.Run("a held merge retry marks nothing", func(t *testing.T) {
				t.Parallel()
				pool, engine, clock := signedOffLast(t)
				outboxRan(t, pool)
				clock.now = clock.now.Add(time.Second)
				holdFrom(t, pool, "LEGION-208", phase.Merging)
				holdTask(t, pool, engine, "LEGION-208", "")
				applyRefusingNothing(t, pool, engine, intake.RetryOrEscalate{Issue: "LEGION-208", Decision: intake.RetryDecision,
					Reason: "the merger failed"})
				assertWalksAt(t, pool, engine, "LEGION-208", phase.Merging, record.TaskPlace{Kind: record.PlaceMerge})
				start := mergerStart(t, pool, "LEGION-208", "after the held merge's retry")
				if !start.ResendEntry || start.AfterSignOff {
					t.Fatalf("the merger's start the held merge's retry wrote = %+v, want the entry sent again and no afterSignOff", start)
				}
			})

			t.Run("a CI settlement's wake marks nothing", func(t *testing.T) {
				t.Parallel()
				pool, engine, clock := signedOffLast(t)
				outboxRan(t, pool)
				seedReleasedClaimOf(t, pool, "LEGION-208", claim.RoleMerger, "session-merger", 1)
				engine.cfg.Pods = wakePods(t, pool)
				clock.now = clock.now.Add(time.Second)
				applyFacts(t, pool, engine)("settled", settlement("head", "build"))
				if start := oneWakeOf(t, pool, "LEGION-208", claim.RoleMerger, pods.WakeChecks, "head"); start.AfterSignOff {
					t.Fatalf("the merger's wake on a CI settlement = %+v, want no afterSignOff", start)
				}
			})
		})
	}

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
