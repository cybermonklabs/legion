package admit

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// reviewedRoot records key as a root of a live tree of its own in reviewing, holding the cap's
// slot index since keptAdmittedAt and waiting on the Dispatch issues waits names, with what a
// review of its round reads: its approved design gate, its pull request #42 open at head-42 and
// mergeable, and its reviewer's round completed on that head. It answers the slot.
func reviewedRoot(t *testing.T, pool *pgxpool.Pool, key string, index int, waits ...string) record.Slot {
	t.Helper()
	slot := slottedRoot(t, pool, key, phase.Reviewing, "needs_review", "B", index, waits...)
	seedGate(t, pool, record.DesignGate{Issue: key, ArtifactID: "spec-" + key, LatestVersion: 1, ApprovedVersion: new(1)})
	pwPullRequest(t, pool, key, record.PullRequestOpen)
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

// queuedWork records the work the cap and the P0 bound hold back in every case below: a P0 issue
// that already holds a slot, which puts the P0 bound of one at its bound, and two issues that never
// started, one P0 and one ordinary, each waiting in the line for its first phase. It answers the
// P0 holder's slot.
func queuedWork(t *testing.T, pool *pgxpool.Pool) record.Slot {
	t.Helper()
	p0Holder(t, pool, "LEGION-1", "A", record.P0)
	p0Queued(t, pool, "LEGION-90", "0", record.P0, nil)
	seedWaiting(t, pool, "LEGION-91", "Z")
	var held record.Slot
	for _, slot := range slots(t, pool) {
		if slot.Issue == "LEGION-1" {
			held = slot
		}
	}
	return held
}

// startsNoQueuedWork fails unless neither issue queuedWork left waiting holds a slot: a reviewed
// issue's continuation starts no P0 issue past the bound and no issue that never started.
func startsNoQueuedWork(t *testing.T, pool *pgxpool.Pool, why string) {
	t.Helper()
	for _, key := range []string{"LEGION-90", "LEGION-91"} {
		if holdsSlot(t, pool, key) {
			t.Fatalf("slots = %#v, want %s holding none: %s", slots(t, pool), key, why)
		}
	}
}

// keepsTuples fails unless each slot of want still stands with the same index and grant time: a
// slot released and granted again reads as another tuple. Slots beside them are not read.
func keepsTuples(t *testing.T, pool *pgxpool.Pool, want []record.Slot) {
	t.Helper()
	got := map[string]record.Slot{}
	for _, slot := range slots(t, pool) {
		got[slot.Issue] = slot
	}
	for _, slot := range want {
		if held, ok := got[slot.Issue]; !ok || held.Index != slot.Index || !held.AdmittedAt.Equal(slot.AdmittedAt) {
			t.Fatalf("slots = %#v, want %s keeping its slot %#v", slots(t, pool), slot.Issue, slot)
		}
	}
}

// A real approval — a maintainer's review of the head the reviewer completed its round on, applied
// as the daemon applies a GitHub fact, with the admission pass in its transaction — is where an
// issue's work passes its review. From there the issue's
// work goes on without a new grant: the slot it held at the review stays the same tuple, and a
// worker it needs starts on a slot it already holds. That holds under a full cap and a P0 bound at
// its bound, and it starts no other work: the P0 issue waiting for its first phase holds no slot
// past the bound after any step, and the ordinary issue waiting for its first phase takes no slot
// but one another issue gave back.
//
// The readings of claimability are the outbox's own (record.Store.DueRows, through startsOf).
func TestARealApprovalKeepsApprovedWorkMovingUnderTheCap(t *testing.T) {
	t.Run("the approval keeps the slot, and a send-back runs on it before any pass", func(t *testing.T) {
		pool := migratedPool(t)
		admission := pwAdmission(t, 1)
		admission.UseP0Bound(new(1))
		const reviewed = "LEGION-200"
		kept := reviewedRoot(t, pool, reviewed, 0)
		p0 := queuedWork(t, pool)

		tick(t, pool, admission, "pass-in-reviewing")
		assertSlots(t, pool, []record.Slot{kept, p0})
		startsNoQueuedWork(t, pool, "the cap and the P0 bound are full")

		approve(t, pool, admission, reviewed)
		assertSlots(t, pool, []record.Slot{kept, p0})
		startsNoQueuedWork(t, pool, "the approval's pass gives no slot to work that never started")

		// The engine alone applies the move back, so the reading after it is of the start the
		// transition wrote, before any admission pass could grant the issue a slot.
		by, generation, entry := rootArchitectsRead(t, pool, reviewed)
		accepted(t, pool, "sent-back", intake.BackwardMove{Issue: reviewed, Requester: claim.RoleArchitect,
			To: phase.Implementing, Reason: "the change needs work the acceptance found", By: by, Generation: generation, Entry: entry},
			admission.engine)
		standsIn(t, pool, reviewed, phase.Implementing, "the architect sent the work back to implementing")
		onItsSlot(t, pool, reviewed, claim.RoleImplementer, "the send-back starts the implementer on the slot the issue kept")
		assertSlots(t, pool, []record.Slot{kept, p0})

		tick(t, pool, admission, "pass-after-the-send-back")
		assertSlots(t, pool, []record.Slot{kept, p0})
		onItsSlot(t, pool, reviewed, claim.RoleImplementer, "the pass after the send-back leaves the implementer on the same slot")
		startsNoQueuedWork(t, pool, "the send-back takes no new slot")
	})

	// An issue that gives its slot back for a wait before its approval (releaseSlotsForWaits)
	// holds none when the approval comes, and the slot it gave back has gone to the ordinary issue
	// at the head of the line. Its acceptance's sign-off starts its retro all the same.
	t.Run("work that gave its slot back for a wait before the approval is not stopped past it", func(t *testing.T) {
		pool := migratedPool(t)
		admission := pwAdmission(t, 1)
		admission.UseP0Bound(new(1))
		const released, prerequisite = "LEGION-220", "LEGION-920"
		reviewedRoot(t, pool, released, 0, prerequisite)
		seedMirror(t, pool, prerequisite, "in_progress")
		queuedWork(t, pool)

		tick(t, pool, admission, "pass-in-reviewing")
		if got := issue(t, pool, released); holdsSlot(t, pool, released) || got.ReleasedForWaitAt == nil {
			t.Fatalf("%s on slots %#v carries the release mark %v, want its slot given back for its wait on %s",
				released, slots(t, pool), got.ReleasedForWaitAt, prerequisite)
		}
		if !holdsSlot(t, pool, "LEGION-91") || holdsSlot(t, pool, "LEGION-90") {
			t.Fatalf("slots = %#v, want the slot the wait gave back on the ordinary issue at the head of the line, and none on the P0 issue past the bound",
				slots(t, pool))
		}
		holder := slots(t, pool)

		approve(t, pool, admission, released)
		assertSlots(t, pool, holder)

		by, generation, entry := rootArchitectsRead(t, pool, released)
		accepted(t, pool, "sign-off", intake.SignOff{Issue: released, By: by, Generation: generation, Entry: entry},
			admission.engine, admission)
		standsIn(t, pool, released, phase.Retro, "the sign-off moves it to its retro")
		claimableFor(t, pool, released, claim.RoleImplementer, "the retro of work approved while it held no slot is not stopped")
		if holdsSlot(t, pool, "LEGION-90") {
			t.Fatalf("slots = %#v, want the P0 issue past the bound holding none", slots(t, pool))
		}
		keepsTuples(t, pool, holder)
	})
}
