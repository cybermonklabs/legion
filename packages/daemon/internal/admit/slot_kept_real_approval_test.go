package admit

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// reviewedRoot records key as a root of a live tree of its own in reviewing, holding the cap's
// slot index since keptAdmittedAt and waiting on the Dispatch issues waits names, with what a
// review of its round reads: its approved design gate, its pull request #42 open at head-42 and
// mergeable, and its reviewer's round completed on that head. It answers the slot.
func reviewedRoot(t *testing.T, pool *pgxpool.Pool, key string, index int, waits ...string) record.Slot {
	t.Helper()
	return reviewedRootOnPR(t, pool, key, index, 42, waits...)
}

// reviewedRootOnPR is reviewedRoot with a distinct pull request number in a shared repository.
func reviewedRootOnPR(t *testing.T, pool *pgxpool.Pool, key string, index, number int, waits ...string) record.Slot {
	t.Helper()
	slot := slottedRoot(t, pool, key, phase.Reviewing, "needs_review", "B", index, waits...)
	seedGate(t, pool, record.DesignGate{Issue: key, ArtifactID: "spec-" + key, LatestVersion: 1, ApprovedVersion: new(1)})
	pwPullRequestNumbered(t, pool, key, number, record.PullRequestOpen)
	spSeedPhase(t, pool, record.PhaseRow{Issue: key, Role: claim.RoleReviewer, Claim: "reviewer", Summary: pwReviewSummary,
		HandoffCommit: "head-42", HandoffRecord: "review-1", HandoffVersion: 1, CompletedAt: fixedNow.Add(-time.Hour),
		Entry: 1, EntryRaisedAt: fixedNow.Add(-2 * time.Hour)})
	return slot
}

// approve applies a maintainer's approval of head-42 as the daemon applies a GitHub fact: through
// the mirror of Dispatch's issues, the workflow engine and the admission pass, in one transaction
// (pwApplied). It fails unless the approval moves key from reviewing to accepting.
func approve(t *testing.T, pool *pgxpool.Pool, admission *Admission, key string) {
	t.Helper()
	pwApplied(t, pool, admission, "github", "approval-"+key, pwReview("APPROVED", "the change is right"))
	standsIn(t, pool, key, phase.Accepting, "the approval of the head the reviewer completed its round on moves it to its acceptance")
}

// TestARealApprovalKeepsApprovedWorkMovingUnderTheCap applies GitHub approvals in the same
// transaction as admission. Approved work keeps its row by its phase, or its permit takes back a
// row it gave up for a wait, even under a full ceiling. The approved work's next start can be
// claimed, but no new run takes a slot. An old-head approval moves nothing.
func TestARealApprovalKeepsApprovedWorkMovingUnderTheCap(t *testing.T) {
	t.Parallel()
	t.Run("the approval keeps the slot, and a send-back runs on it before any pass", func(t *testing.T) {
		pool := migratedPool(t)
		admission := pwAdmission(t, 1)
		const reviewed, fresh = "LEGION-200", "LEGION-91"
		kept := reviewedRoot(t, pool, reviewed, 0)
		seedWaiting(t, pool, fresh, "Z")

		tick(t, pool, admission, "pass-in-reviewing")
		assertSlots(t, pool, []record.Slot{kept})
		heldWithNoSlot(t, pool, fresh)

		approve(t, pool, admission, reviewed)
		assertSlots(t, pool, []record.Slot{kept})
		heldWithNoSlot(t, pool, fresh)

		// The engine alone applies the move back, so the reading after it is of the start the
		// transition wrote, before any admission pass could grant the issue a slot.
		by, generation, entry := rootArchitectsRead(t, pool, reviewed)
		accepted(t, pool, "sent-back", intake.BackwardMove{Issue: reviewed, Requester: claim.RoleArchitect,
			To: phase.Implementing, Reason: "the change needs work the acceptance found", By: by, Generation: generation, Entry: entry},
			admission.engine)
		standsIn(t, pool, reviewed, phase.Implementing, "the architect sent the work back to implementing")
		onItsSlot(t, pool, reviewed, claim.RoleImplementer, "the send-back starts the implementer on the slot the issue kept")
		assertSlots(t, pool, []record.Slot{kept})

		tick(t, pool, admission, "pass-after-the-send-back")
		assertSlots(t, pool, []record.Slot{kept})
		onItsSlot(t, pool, reviewed, claim.RoleImplementer, "the pass after the send-back leaves the implementer on the same slot")
		heldWithNoSlot(t, pool, fresh)
	})

	t.Run("the approved run takes back the row it gave up for a wait", func(t *testing.T) {
		pool := migratedPool(t)
		admission := pwAdmission(t, 1)
		const released, prerequisite, fresh = "LEGION-220", "LEGION-920", "LEGION-91"
		reviewedRoot(t, pool, released, 0, prerequisite)
		seedMirror(t, pool, prerequisite, "in_progress")
		seedWaiting(t, pool, fresh, "Z")

		tick(t, pool, admission, "pass-in-reviewing")
		if got := issue(t, pool, released); holdsSlot(t, pool, released) || got.ReleasedForWaitAt == nil {
			t.Fatalf("%s on slots %#v carries the release mark %v, want its slot given back for its wait on %s",
				released, slots(t, pool), got.ReleasedForWaitAt, prerequisite)
		}
		if !holdsSlot(t, pool, fresh) {
			t.Fatalf("slots = %#v, want the slot the wait gave back on the new run at the head of the line", slots(t, pool))
		}
		holders := slots(t, pool)
		const waiting = "LEGION-92"
		seedWaiting(t, pool, waiting, "A")

		approve(t, pool, admission, released)
		keptAdmittedNow(t, pool, released)
		restored := slots(t, pool)
		if len(restored) != 2 {
			t.Fatalf("slots after approval = %+v, want the new run's and the approved run's above the ceiling of one", restored)
		}
		for _, slot := range holders {
			if !slices.ContainsFunc(restored, func(got record.Slot) bool {
				return got.Issue == slot.Issue && got.Index == slot.Index && got.AdmittedAt.Equal(slot.AdmittedAt)
			}) {
				t.Fatalf("slots after approval = %+v, want the competing slot unchanged: %+v", restored, slot)
			}
		}
		heldWithNoSlot(t, pool, waiting)

		signOffForKeptSlot(t, pool, admission, released)
		standsIn(t, pool, released, phase.Retro, "the sign-off starts its retro")
		onItsSlot(t, pool, released, claim.RoleImplementer, "the retro runs on the row the permit took back")
		retro, _ := keptWorkerStart(t, pool, released, claim.RoleImplementer)
		keptClaimsStartOf(t, pool, retro, claim.RoleImplementer, phase.Retro)
		// Any new grant in a later pass would now have a different grant time.
		admission.now = func() time.Time { return fixedNow.Add(time.Minute) }
		tick(t, pool, admission, "pass-after-sign-off")
		assertSlots(t, pool, restored)
		heldWithNoSlot(t, pool, waiting)

		// In implementing the wait would give back the slot again. End it before sending
		// the work back, so the next pass tests the send-back rather than the link rule.
		pwApplied(t, pool, admission, "dispatch", "prerequisite-done", intake.DispatchIssue{
			Key: prerequisite, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "done", Title: prerequisite,
		})
		sendBackKeptWork(t, pool, admission, released, phase.Retro)
		onItsSlot(t, pool, released, claim.RoleImplementer, "the send-back runs on the row the permit took back")
		implementer, _ := keptWorkerStart(t, pool, released, claim.RoleImplementer)
		keptClaimsStartOf(t, pool, implementer, claim.RoleImplementer, phase.Implementing)
		tick(t, pool, admission, "pass-after-send-back")
		assertSlots(t, pool, restored)
		heldWithNoSlot(t, pool, waiting)
	})

	t.Run("approval of an earlier head restores no slot", func(t *testing.T) {
		pool := migratedPool(t)
		admission := pwAdmission(t, 1)
		const reviewed, prerequisite = "LEGION-220", "LEGION-920"
		reviewedRoot(t, pool, reviewed, 0, prerequisite)
		seedMirror(t, pool, prerequisite, "in_progress")
		seedWaiting(t, pool, "LEGION-91", "Z")
		inTx(t, pool, func(tx pgx.Tx) {
			records, ctx := record.NewStore(), t.Context()
			pr, err := records.PullRequest(ctx, tx, reviewed)
			if err != nil || pr == nil {
				t.Fatalf("read the pull request of %s: %v", reviewed, err)
			}
			pr.HeadSHA = "head-after-the-review"
			if err := records.PutPullRequest(ctx, tx, *pr); err != nil {
				t.Fatalf("record the pull request's newer head: %v", err)
			}
		})
		tick(t, pool, admission, "release-before-approval")
		heldWithNoSlot(t, pool, reviewed)
		holders := slots(t, pool)

		review := pwReview("APPROVED", "the earlier head is right")
		review.HeadSHA = "head-after-the-review"
		pwApplied(t, pool, admission, "github", "approval-of-earlier-head", review)
		standsIn(t, pool, reviewed, phase.Reviewing, "the reviewer's round and the approval concern an earlier head")
		heldWithNoSlot(t, pool, reviewed)
		assertSlots(t, pool, holders)
	})

	// An owner's plan with no review between the implementer and the acceptance: the run gave its
	// row back for a wait in implementing, and in accepting it waits on nothing (accepting gives no
	// row back for a wait), so its permit takes the row back in the completion's own pass. A
	// review after the acceptance waits on the prerequisite again and gives the row back for it.
	for _, tc := range []struct {
		name  string
		next  phase.Phase
		steps []string
	}{
		{"an owner plan has no review", phase.Retro, []string{"implementer", "acceptance:owner"}},
		{"an owner plan accepts before review", phase.Reviewing, []string{"implementer", "acceptance:owner", "reviewer"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := pwAdmission(t, 1)
			const work, prerequisite, fresh = "LEGION-230", "LEGION-930", "LEGION-91"
			slottedRoot(t, pool, work, phase.Implementing, "in_progress", "B", 0, prerequisite)
			seedGate(t, pool, record.DesignGate{Issue: work, ArtifactID: "spec-" + work, LatestVersion: 1, ApprovedVersion: new(1)})
			pwPullRequest(t, pool, work, record.PullRequestOpen)
			seedKeptSlotPlan(t, pool, work, 1, tc.steps...)
			seedMirror(t, pool, prerequisite, "in_progress")
			seedWaiting(t, pool, fresh, "Z")
			tick(t, pool, admission, "release-in-implementing")
			heldWithNoSlot(t, pool, work)
			if !holdsSlot(t, pool, fresh) {
				t.Fatalf("slots = %+v, want the new run holding the row the wait gave back", slots(t, pool))
			}

			// The completion comes from the claim that runs the step, the only one the step-worker
			// fence takes (intake.StepWorkerFence).
			accepted(t, pool, "implementation-complete", intake.HandoffComplete{Issue: work, Role: claim.RoleImplementer,
				Generation: 1, Claim: roleToken(t, work, claim.RoleImplementer), Commit: "head-42", Summary: "implemented",
				HandoffRecord: "implement-1", HandoffVersion: 1}, admission.engine, admission)
			standsIn(t, pool, work, phase.Accepting, "the implementer handed work to its owner, not a reviewer")
			if !holdsSlot(t, pool, work) || !holdsSlot(t, pool, fresh) {
				t.Fatalf("slots = %+v, want the new run's row and the row %s's permit took back in accepting", slots(t, pool), work)
			}

			signOffForKeptSlot(t, pool, admission, work)
			standsIn(t, pool, work, tc.next, "the owner signed off without a reviewer approval")
			role := phase.RoleFor(tc.next)
			id, marked := keptWorkerStart(t, pool, work, role)
			if tc.next == phase.Reviewing {
				if holdsSlot(t, pool, work) || !marked || keptDue(t, pool, work, id) {
					t.Fatalf("the review start %d is marked %t on slots %+v, want it marked and not due: the review waits on %s again",
						id, marked, slots(t, pool), prerequisite)
				}
				if _, claimed := keptClaim(t, pool, id); claimed {
					t.Fatalf("the review start %d was claimed while its run waits on %s", id, prerequisite)
				}
			} else {
				onItsSlot(t, pool, work, role, "the retro runs on the row the permit took back")
				if _, claimed := keptClaim(t, pool, id); !claimed {
					t.Fatalf("the retro start %d could not be claimed on its row", id)
				}
			}
		})
	}
}

// seedKeptSlotPlan records the owner's plan with task a already running at the named step.
func seedKeptSlotPlan(t *testing.T, pool *pgxpool.Pool, key string, position int, words ...string) {
	t.Helper()
	version, tasks, _ := ownersPlanRows(t, key, key, 1, record.PlanTask{
		State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceStep, Position: position},
	})
	roles := plan.BuiltinRoles()
	steps := make([]record.PlanStep, 0, len(words))
	for i, word := range words {
		role, agent, _ := strings.Cut(word, ":")
		steps = append(steps, record.PlanStep{Issue: key, Generation: version.Generation, Task: tasks[0].Task,
			Position: i + 1, Role: role, Type: roles[role].Type, AgentKey: agent})
	}
	inTx(t, pool, func(tx pgx.Tx) {
		if err := record.NewStore().PutPlan(t.Context(), tx, version, tasks, steps); err != nil {
			t.Fatalf("seed the plan of %s: %v", key, err)
		}
	})
}

// signOffForKeptSlot applies the owner's sign-off with the generation and step its route reads.
func signOffForKeptSlot(t *testing.T, pool *pgxpool.Pool, admission *Admission, key string) {
	t.Helper()
	by, generation, entry := rootArchitectsRead(t, pool, key)
	accepted(t, pool, "sign-off-"+key, intake.SignOff{Issue: key, By: by, Generation: generation, Entry: entry},
		admission.engine, admission)
}

// claimableWithoutSlot checks the outbox lists a phase worker's start with no slot mark.
func claimableWithoutSlot(t *testing.T, pool *pgxpool.Pool, key string, role claim.Role, why string) {
	t.Helper()
	if start := claimableFor(t, pool, key, role, why); start.needsSlot {
		t.Fatalf("the start of %s = %+v, want no slot mark: %s", key, start, why)
	}
}
