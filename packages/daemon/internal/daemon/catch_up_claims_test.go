package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestAnUnreadCatchUpLeavesWhatAnotherRowOrAStartHolds(t *testing.T) {
	t.Parallel()
	holders := map[string]func(*publishedCatchUp) (int64, record.DeliveryHold){
		"a later catch-up": func(c *publishedCatchUp) (int64, record.DeliveryHold) {
			return c.next().row.ID, record.DeliveryHold{}
		},
		"the task of a start": func(c *publishedCatchUp) (int64, record.DeliveryHold) {
			return 0, c.startHolds()
		},
	}
	heard := map[string]func(*publishedCatchUp){
		"its answer was lost":                       (*publishedCatchUp).losesTheAnswer,
		"it was told and what it named still stood": func(c *publishedCatchUp) { c.losesTheAnswer(); c.told() },
	}
	ends := map[string]func(*publishedCatchUp){
		"the stored notice that it expired":            func(c *publishedCatchUp) { c.ends(listenerwire.ReasonExpired) },
		"the stored notice that its reader refused it": func(c *publishedCatchUp) { c.ends(listenerwire.ReasonRecipientRefused) },
		"the answer to its next send": func(c *publishedCatchUp) {
			tree := treeSnapshot{}
			tree.root.Key = "INFRA-12"
			if err := c.runner.noticeUnread(c.t.Context(), c.row, c.notice, tree, storedArchitect(c.t, "INFRA-12"), "ended"); err != nil {
				c.t.Fatalf("end the catch-up by the answer to its next send: %v", err)
			}
		},
	}
	for holder, take := range holders {
		for before, hear := range heard {
			for end, unread := range ends {
				t.Run(before+", then "+holder+" holds it, then "+end, func(t *testing.T) {
					t.Parallel()
					c := newPublishedCatchUp(t)
					hear(c)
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
					stands("UNKNOWN: before its end")
					unread(c)
					stands("after its end")
				})
			}
		}
	}
}

func TestADecisionOwedAgainTakesTheHolderOfAnOlderOneAlone(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		stored, again time.Duration
		keepsHolder   bool
		stands        time.Duration
	}{
		{"the same decision", 0, 0, true, 0},
		{"an older decision", -time.Hour, 0, false, 0},
		{"a newer decision", time.Hour, 0, true, time.Hour},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := newPublishedCatchUp(t)
			owed := c.answer
			c.write("keep the decision that stands, held by a start", func(ctx context.Context, tx pgx.Tx) error {
				_, err := tx.Exec(ctx, "update parked_decisions set at = $2, claimed_by = null, held_by_claim = 'a-start', held_by_delivery = 'its-task' where ref = $1",
					owed.Ref, owed.At.Add(tc.stored))
				return err
			})
			c.write("owe the decision again", func(ctx context.Context, tx pgx.Tx) error {
				return c.runner.records.OweDecisionAgain(ctx, tx, owed)
			})
			var at time.Time
			var holder string
			if err := c.pool.QueryRow(t.Context(), "select at, coalesce(held_by_claim, '') from parked_decisions where ref = $1", owed.Ref).Scan(&at, &holder); err != nil {
				t.Fatalf("read the decision: %v", err)
			}
			if !at.Equal(owed.At.Add(tc.stands)) || (holder == "a-start") != tc.keepsHolder {
				t.Fatalf("the decision of %s is held by %q; want the one of %s, with its holder: %t", at, holder, owed.At.Add(tc.stands), tc.keepsHolder)
			}
		})
	}
}
