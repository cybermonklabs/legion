package admit

import (
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// TestAHoldBeforeTheRetroTakesASlotOnlyWhereTheRetroMayStart checks that a parent's real
// approval frees its slot while a working child holds its default task's retro start. The
// child's close restores a bound parent's slot in the same fact that starts its retro. An
// approval made under the earlier slot rule starts the retro on the same close without a slot.
//
// Two issues whose work came back compete for the slots the hold and the close free: the first
// takes the slot the parent's hold gave back, and the second stands in the line ahead of the
// parent, since its owed start is older than the retro start the child's close writes. So the
// bound parent can hold a slot after that close only through its approval's restore, never
// through the line, and the second competitor takes the slot the child freed only where no
// approval owes the parent one.
func TestAHoldBeforeTheRetroTakesASlotOnlyWhereTheRetroMayStart(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		bound bool
	}{
		{"a current approval restores the slot when the child leaves", true},
		{"an approval under the earlier slot rule starts without a slot", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := pwAdmission(t, 2)
			const parent, child = "LEGION-610", "LEGION-611"
			parentSlot := reviewedRoot(t, pool, parent, 0)
			seedKeptSlotPlan(t, pool, parent, 2, "implementer", "reviewer")
			useDefaultPlanSource(t, pool, parent, 1)
			midPhaseChild(t, pool, parent, child, phase.Implementing, "in_progress")
			seedMirrorChild(t, pool, child, "in_progress", parent)
			childSlot := record.Slot{Issue: child, Index: 1, AdmittedAt: keptAdmittedAt}
			inTx(t, pool, func(tx pgx.Tx) {
				records := record.NewStore()
				for _, slot := range []record.Slot{parentSlot, childSlot} {
					if err := records.PutSlot(t.Context(), tx, slot); err != nil {
						t.Fatal(err)
					}
				}
				if tc.bound {
					parentRow, err := records.Issue(t.Context(), tx, parent)
					if err != nil || parentRow == nil || parentRow.ChildrenWait == nil {
						t.Fatalf("read the native terminal wait: %v, issue %+v", err, parentRow)
					}
					if err := records.BindSlot(t.Context(), tx, parent, record.SlotBinding{Tree: parent, Generation: parentRow.Generation,
						Task: parentRow.ChildrenWait.Owner.String(), PullRequest: 42, ReviewEntry: 1, Head: "head-42", ApprovedAt: fixedNow}); err != nil {
						t.Fatal(err)
					}
				}
			})
			assertSlots(t, pool, []record.Slot{parentSlot, childSlot})

			writer := admission
			if !tc.bound {
				writer = earlierSlotAdmission(2)
			}
			pwApplied(t, pool, writer, "github", "approval-of-parent", pwReview("APPROVED", "the change is right"))
			assertRetroWait(t, pool, parent, child, "after the approving fact")
			assertSlots(t, pool, []record.Slot{childSlot})
			tick(t, pool, admission, "pass-while-child-works")
			assertRetroWait(t, pool, parent, child, "after another pass with its child still working")
			assertSlots(t, pool, []record.Slot{childSlot})

			const first, second = "LEGION-620", "LEGION-621"
			competing(t, pool, first)
			tick(t, pool, admission, "pass-gives-the-slot-the-hold-freed")
			if !holdsSlot(t, pool, first) {
				t.Fatalf("slots = %+v, want %s holding the slot the parent's hold gave back", slots(t, pool), first)
			}
			competing(t, pool, second)
			tick(t, pool, admission, "pass-at-a-full-cap")
			assertRetroWait(t, pool, parent, child, "with the cap full and its child still working")
			heldWithNoSlot(t, pool, second)

			pwApplied(t, pool, admission, "dispatch", "last-child-done", intake.DispatchIssue{
				Key: child, ResolvedRepo: "acme/widgets", Seq: 3, Type: "issue.updated", Status: "done", Title: child, Parent: parent, Rank: child,
			})
			// No tick here: a lane can read the start as soon as the child's close commits.
			standsIn(t, pool, child, phase.Done, "the last child left the workflow")
			assertRetroStarted(t, pool, parent, "when its child left")
			if got := issue(t, pool, parent); got.ChildrenWait != nil {
				t.Fatalf("%s after its retro started has wait %+v, want none", parent, got.ChildrenWait)
			}
			id, _ := keptWorkerStart(t, pool, parent, claim.RoleImplementer)
			if tc.bound {
				keptAdmittedNow(t, pool, parent)
				if got := slots(t, pool); len(got) != 2 || !holdsSlot(t, pool, first) {
					t.Fatalf("slots after the child's close = %+v, want %s's slot and the bound parent's new slot", got, first)
				}
				heldWithNoSlot(t, pool, second)
				onItsSlot(t, pool, parent, claim.RoleImplementer, "the restored slot is present when the retro starts")
				keptClaimsStartOf(t, pool, id, claim.RoleImplementer, phase.Retro)
			} else {
				if holdsSlot(t, pool, parent) || !holdsSlot(t, pool, first) || !holdsSlot(t, pool, second) {
					t.Fatalf("slots after the child's close = %+v, want the two competitors holding the cap and %s none", slots(t, pool), parent)
				}
				claimableWithoutSlot(t, pool, parent, claim.RoleImplementer, "the approval predates slot bindings")
				if _, claimed := keptClaim(t, pool, id); !claimed {
					t.Fatalf("the unmarked retro start %d could not be claimed without a slot", id)
				}
			}
		})
	}
}

func assertRetroWait(t *testing.T, pool *pgxpool.Pool, parent, child, when string) {
	t.Helper()
	got := issue(t, pool, parent)
	wait := got.ChildrenWait
	if got.Phase != phase.AwaitingChildren || got.Hold != nil || wait == nil || wait.Start != phase.Retro ||
		!slices.Equal(wait.Children, []string{child}) {
		t.Fatalf("%s %s = phase %s, hold %+v, wait %+v; want awaiting_children holding retro for %s", parent, when, got.Phase, got.Hold, wait, child)
	}
	plan := storedPlanAt(t, pool, parent, got.Generation)
	if plan == nil || len(plan.Tasks) != 1 || plan.Tasks[0].ID != wait.Owner || plan.Tasks[0].State != record.TaskRunning ||
		plan.Tasks[0].HoldReason != "" || plan.Tasks[0].Place != (record.TaskPlace{Kind: record.PlaceRetro}) {
		t.Fatalf("%s %s has plan %+v, want the wait's owner %s running at retro without a legacy hold", parent, when, plan, wait.Owner)
	}
	if n := phaseStarts(t, pool, parent, claim.RoleImplementer, phase.Retro); n != 0 {
		t.Fatalf("%s %s started its retro %d times, want none yet", parent, when, n)
	}
}
