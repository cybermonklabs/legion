package supervise

import (
	"testing"
)

// A red test of the tester's (dispatch://INFRA-7662, R3 and R4): a turn that confirmed the task
// tentatively ends in a decision whose claim write the store refuses, so the claim is built again
// over its stored row, which still holds the claim working and the confirmation marked tentative.
// The rebuild takes that confirmation back (takeBackStoredTentative) and arms the restart's
// question of a working claim (askFirst). The prompt's result then comes, and the end of the turn
// it reports was the refused decision's, so the result's own handling must still leave the claim
// able to end that turn: the task is retired as served once its turn has ended (R3), and the claim
// does not stay working with nothing that asks whether the turn is over.
func TestATurnEndTheStoreRefusedDoesNotLeaveTheClaimWorkingAfterTheResult(t *testing.T) {
	for _, tc := range []struct {
		name string
		// confirm drives the claim into a turn that confirms the task tentatively, and answers the
		// rig and the delivery whose result comes.
		confirm func(t *testing.T) *heldRig
	}{
		{"the send's own turn, before its acknowledgement", func(t *testing.T) *heldRig {
			r := sendOut(t, queuedClaim(), heldTask())
			r.ownTurnDuringSend()
			return r
		}},
		{"the held prompt's own turn, after the agent's run", func(t *testing.T) *heldRig {
			r := heldInOwnRun(t, queuedClaim(), heldTask())
			h := r.h
			h.mustQuiet(StreamTurnEnd{Claim: h.token}) // the agent's own run ends
			h.must(StreamTurnStart{Claim: h.token})    // the held prompt's turn
			if p := h.pending(); p.ID != r.sent || p.ConfirmedAt.IsZero() {
				t.Fatalf("the held prompt's turn left %+v, want %s confirmed tentatively: this test proves nothing", p, r.sent)
			}
			return r
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := tc.confirm(t)
			h := r.h
			if p := h.pending(); p.ConfirmedAt.IsZero() {
				t.Fatalf("the turn left %+v unconfirmed, want it confirmed tentatively: this test proves nothing", p)
			}

			// The turn ends, and the store refuses the claim write of that decision.
			h.store.fail("PutClaim", checkRefusal())
			h.store.fail("PutClaimAndDelivery", checkRefusal())
			if err := h.m.Handle(h.ctx, StreamTurnEnd{Claim: h.token}); err == nil {
				t.Fatal("the turn's end was written, want the store's refusal: this test proves nothing")
			}
			h.store.fail("PutClaim", nil)
			h.store.fail("PutClaimAndDelivery", nil)
			if got := h.state(); got != StateWorking {
				t.Fatalf("after the refused turn end the claim is %s, want it rebuilt working from its row: this test proves nothing", got)
			}

			// The prompt's result, of the turn that ended.
			_ = h.m.Handle(h.ctx, StreamPromptResult{Claim: h.token, DeliveryID: r.sent, AgentInvoked: true})
			r.conn.answer(nil)
			h.settle(h.m)

			asked := r.conn.states()
			for range 10 {
				h.advance(testProbe)
				_ = h.m.Handle(h.ctx, h.sweep())
				h.settle(h.m)
			}
			c := h.claim()
			if c.State == StateWorking || c.Pending != nil {
				t.Fatalf("ten sweeps after the result the claim is %s holding %s, and get_state was asked %d times since the result: the turn the refused decision ended is still open, and nothing asks whether it is over; want the task retired as served and the claim out of the turn",
					c.State, pendingID(c.Pending), r.conn.states()-asked)
			}
		})
	}
}
