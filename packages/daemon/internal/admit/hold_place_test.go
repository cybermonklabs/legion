package admit

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func heldLine(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	slotTree(t, pool, true)
	parent := "LEGION-1"
	putIssue(t, pool, record.Issue{Key: "LEGION-2", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject,
		Title: "LEGION-2", Tree: "LEGION-1", Parent: &parent, Phase: phase.Admitted, Generation: 1, Status: "todo", DispatchStatus: "todo", Rank: "B"})
	seedWaiting(t, pool, "LEGION-9", "0")
}

func heldListing() intake.DispatchIssue {
	return intake.DispatchIssue{Key: "LEGION-9", ResolvedRepo: "acme/widgets", Title: "LEGION-9", Status: "todo", Rank: "0", HandedOver: true, Seq: 20}
}

func reachConsumer(t *testing.T, pool *pgxpool.Pool, admission *Admission, eventID string) {
	t.Helper()
	if _, err := applyRankedFact(t, context.Background(), pool, "dispatch", eventID, consumerAt(admission, 100, true), admission); err != nil {
		t.Fatalf("apply the consumer position %s: %v", eventID, err)
	}
}

func TestAHeldCandidateKeepsItsPlaceWhileAChildOfAnotherTreeTakesAFreeSlot(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		hold    func(t *testing.T, admission *Admission)
		release func(t *testing.T, pool *pgxpool.Pool, admission *Admission)
	}{
		{
			name: "the Dispatch consumer's hold",
			hold: func(_ *testing.T, admission *Admission) {
				admission.holdDeferred(map[string]intake.DispatchIssue{"LEGION-9": heldListing()}, intake.BarrierAt(heldSource, 100))
			},
			release: func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
				reachConsumer(t, pool, admission, "position-1")
			},
		},
		{
			name: "the boot catch-up's hold",
			hold: func(_ *testing.T, admission *Admission) {
				admission.HoldForCatchUp("LEGION-9")
			},
			release: func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
				admission.ReleaseCatchUp("LEGION-9")
				tick(t, pool, admission, "tick-released")
			},
		},
		{
			name: "both holds",
			hold: func(_ *testing.T, admission *Admission) {
				admission.holdDeferred(map[string]intake.DispatchIssue{"LEGION-9": heldListing()}, intake.BarrierAt(heldSource, 100))
				admission.HoldForCatchUp("LEGION-9")
			},
			release: func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
				reachConsumer(t, pool, admission, "position-1")
				if holdsSlot(t, pool, "LEGION-9") {
					t.Fatalf("slots between the two releases = %#v, want none for LEGION-9: the catch-up's hold is the one release never bypasses", slots(t, pool))
				}
				assertWaitingForSlot(t, pool, []string{"LEGION-9"})
				admission.ReleaseCatchUp("LEGION-9")
				tick(t, pool, admission, "tick-released")
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			heldLine(t, pool)
			admission := newAdmission(t, 2, nil)
			tc.hold(t, admission)

			tickWithChildAdmissions(t, pool, admission, "tick-held", childAdmissionFixture{"LEGION-2", "LEGION-1", 1})
			assertSlots(t, pool, []record.Slot{{Issue: "LEGION-2", Index: 0, AdmittedAt: fixedNow}})
			assertWaitingForSlot(t, pool, []string{"LEGION-9"})
			if starts := architectStarts(t, pool, "LEGION-2"); starts != 1 {
				t.Fatalf("the admitted child has %d architect starts, want one", starts)
			}

			tc.release(t, pool, admission)
			assertSlots(t, pool, []record.Slot{{Issue: "LEGION-2", Index: 0, AdmittedAt: fixedNow}, {Issue: "LEGION-9", Index: 1, AdmittedAt: fixedNow}})
			assertWaitingForSlot(t, pool, nil)
			childStarts := architectStarts(t, pool, "LEGION-2")
			rootStarts := architectStarts(t, pool, "LEGION-9")
			if childStarts != 1 || rootStarts != 1 {
				t.Fatalf("after the held root took its place, the child has %d starts and the root %d, want one each", childStarts, rootStarts)
			}
		})
	}
}
