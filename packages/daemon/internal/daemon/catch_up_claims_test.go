package daemon

import (
	"testing"

	"github.com/sjawhar/envoy/listenerwire"

	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestAnUnreadCatchUpLeavesWhatAnotherRowOrAStartHolds(t *testing.T) {
	t.Parallel()
	for _, reason := range []string{listenerwire.ReasonExpired, listenerwire.ReasonRecipientRefused} {
		for holder, take := range map[string]func(*publishedCatchUp) (int64, record.DeliveryHold){
			"a later catch-up": func(c *publishedCatchUp) (int64, record.DeliveryHold) {
				return c.next().row.ID, record.DeliveryHold{}
			},
			"the task of a start": func(c *publishedCatchUp) (int64, record.DeliveryHold) {
				c.next().sends(notify.Published{Kept: true}, nil)
				return 0, c.startHolds()
			},
		} {
			t.Run(reason+", "+holder, func(t *testing.T) {
				t.Parallel()
				c := newPublishedCatchUp(t)
				c.losesTheAnswer()
				claimed, held := take(c)
				stands := func(when string) {
					t.Helper()
					owed := keptDecisions(t, c.pool, c.runner.records, "INFRA-12")
					if len(owed) != 2 {
						t.Fatalf("%s the decisions owed are %+v, want both that the catch-up named", when, owed)
					}
					for _, decision := range owed {
						if decision.ClaimedBy != claimed || decision.HeldBy != held {
							t.Errorf("%s the decision %s is claimed by row %d and held by %+v, want row %d and %+v",
								when, decision.Ref, decision.ClaimedBy, decision.HeldBy, claimed, held)
						}
					}
					want := keptApprovalRow{approved: c.approval.Approved, latest: c.approval.Latest, claimedBy: claimed,
						heldByClaim: held.Claim, heldByDelivery: held.Delivery}
					if approval, kept := readKeptApproval(t, c.pool, "INFRA-12"); !kept || approval != want {
						t.Errorf("%s the approval owed is %+v (kept %t), want %+v", when, approval, kept, want)
					}
				}
				stands("UNKNOWN: before the stored notice")
				c.ends(reason)
				stands("after the stored notice")
			})
		}
	}
}
