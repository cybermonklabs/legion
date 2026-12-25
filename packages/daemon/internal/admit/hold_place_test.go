package admit

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func heldLine(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	slotTree(t, pool, true)
	parent := "LEGION-1"
	putIssue(t, pool, record.Issue{Key: "LEGION-2", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject,
		Title: "LEGION-2", Tree: "LEGION-1", Parent: &parent, Phase: phase.Admitted, Generation: 1, Status: "todo", DispatchStatus: "todo", Rank: "B"})
	seedWaiting(t, pool, "LEGION-9", "0")
	seedOrder(t, pool, testProject, 1, "LEGION-9", "LEGION-2")
}

func heldListing() intake.DispatchIssue {
	return intake.DispatchIssue{Key: "LEGION-9", ResolvedRepo: "acme/widgets", Title: "LEGION-9", Status: "todo", Rank: "0", HandedOver: true, Seq: 20}
}

func reachConsumer(t *testing.T, pool *pgxpool.Pool, admission *Admission, eventID string) {
	t.Helper()
	position := intake.DispatchConsumerPosition{AckFloorStream: admission.Target(), Idle: true}
	if _, err := applyRankedFact(t, context.Background(), pool, "dispatch", eventID, position, admission); err != nil {
		t.Fatalf("apply the consumer position %s: %v", eventID, err)
	}
}

func TestAHeldCandidateStopsTheLineForAChildOfAnotherTree(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		hold    func(t *testing.T, admission *Admission)
		release func(t *testing.T, pool *pgxpool.Pool, admission *Admission)
	}{
		{
			name: "the Dispatch consumer's hold",
			hold: func(_ *testing.T, admission *Admission) {
				admission.holdDeferred(map[string]intake.DispatchIssue{"LEGION-9": heldListing()}, 100)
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
				admission.holdDeferred(map[string]intake.DispatchIssue{"LEGION-9": heldListing()}, 100)
				admission.HoldForCatchUp("LEGION-9")
			},
			release: func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
				reachConsumer(t, pool, admission, "position-1")
				if holders := slots(t, pool); len(holders) != 0 {
					t.Fatalf("slots between the two releases = %#v, want none: the catch-up's hold is the one release never bypasses", holders)
				}
				assertWaiting(t, pool, []string{"LEGION-9", "LEGION-2"})
				admission.ReleaseCatchUp("LEGION-9")
				tick(t, pool, admission, "tick-released")
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			heldLine(t, pool)
			admission := newAdmission(t, 1, nil)
			tc.hold(t, admission)

			tick(t, pool, admission, "tick-held")
			if holders := slots(t, pool); len(holders) != 0 {
				t.Fatalf("slots under the hold = %#v, want none: a hold stops the pass, so the child behind the held root takes nothing", holders)
			}
			assertWaiting(t, pool, []string{"LEGION-9", "LEGION-2"})

			tc.release(t, pool, admission)
			assertSlots(t, pool, []record.Slot{{Issue: "LEGION-9", Index: 0, AdmittedAt: fixedNow}})
			assertWaiting(t, pool, []string{"LEGION-2"})
		})
	}
}
