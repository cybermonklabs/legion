package admit

import (
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// TestAHoldBeforeTheRetroTakesASlotOnlyWhereTheRetroMayStart checks that a parent's real
// approval frees its slot while a working child holds it before its retro: the wait on the child
// reserves nothing. The child's close starts the parent's retro, and the parent's permit takes
// its row back in the same fact, whatever the count.
//
// Two issues whose work came back compete for the slots the hold and the close free: the first
// takes the slot the parent's hold gave back, and the second stands in the line ahead of the
// parent, since its owed start is older than the retro start the child's close writes. The second
// is a new run and the parent a run that continues, so the parent takes its row first and the
// second still finds the ceiling full.
func TestAHoldBeforeTheRetroTakesASlotOnlyWhereTheRetroMayStart(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := pwAdmission(t, 2)
	const parent, child = "LEGION-610", "LEGION-611"
	parentSlot := reviewedRoot(t, pool, parent, 0)
	seedKeptSlotPlan(t, pool, parent, 2, "implementer", "reviewer")
	midPhaseChild(t, pool, parent, child, phase.Implementing, "in_progress")
	seedMirrorChild(t, pool, child, "in_progress", parent)
	childSlot := record.Slot{Issue: child, Index: 1, AdmittedAt: keptAdmittedAt}
	inTx(t, pool, func(tx pgx.Tx) {
		if err := record.NewStore().PutSlot(t.Context(), tx, childSlot); err != nil {
			t.Fatalf("seed the working child's slot: %v", err)
		}
	})
	assertSlots(t, pool, []record.Slot{parentSlot, childSlot})

	pwApplied(t, pool, admission, "github", "approval-of-parent", pwReview("APPROVED", "the change is right"))
	assertHeldForChildren(t, pool, parent, "after the approving fact")
	assertSlots(t, pool, []record.Slot{childSlot})
	if !record.Continues(issue(t, pool, parent)) {
		t.Fatalf("%s lost its run permit to the hold before its retro: %+v", parent, issue(t, pool, parent).RunPermit)
	}
	tick(t, pool, admission, "pass-while-child-works")
	assertHeldForChildren(t, pool, parent, "after another pass with its child still working")
	assertSlots(t, pool, []record.Slot{childSlot})

	const first, second = "LEGION-620", "LEGION-621"
	competing(t, pool, first)
	tick(t, pool, admission, "pass-gives-the-slot-the-hold-freed")
	if !holdsSlot(t, pool, first) {
		t.Fatalf("slots = %+v, want %s holding the slot the parent's hold gave back", slots(t, pool), first)
	}
	competing(t, pool, second)
	tick(t, pool, admission, "pass-at-a-full-cap")
	assertHeldForChildren(t, pool, parent, "with the cap full and its child still working")
	heldWithNoSlot(t, pool, second)

	pwApplied(t, pool, admission, "dispatch", "last-child-done", intake.DispatchIssue{
		Key: child, ResolvedRepo: "acme/widgets", Seq: 3, Type: "issue.updated", Status: "done", Title: child, Parent: parent, Rank: child,
	})
	// No tick here: a lane can read the start as soon as the child's close commits.
	standsIn(t, pool, child, phase.Done, "the last child left the workflow")
	assertRetroStarted(t, pool, parent, "when its child left")
	id, _ := keptWorkerStart(t, pool, parent, claim.RoleImplementer)
	keptAdmittedNow(t, pool, parent)
	if got := slots(t, pool); len(got) != 2 || !holdsSlot(t, pool, first) {
		t.Fatalf("slots after the child's close = %+v, want %s's slot and the parent's row its permit took back", got, first)
	}
	heldWithNoSlot(t, pool, second)
	onItsSlot(t, pool, parent, claim.RoleImplementer, "the row is back when the retro starts")
	keptClaimsStartOf(t, pool, id, claim.RoleImplementer, phase.Retro)
}
