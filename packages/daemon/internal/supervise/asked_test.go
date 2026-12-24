package supervise

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
)

var askedDelivery = RequestDeliver{Claim: testToken, ID: "outbox:7", Task: "Implement the change.", Phase: phase.Implementing, Generation: 3, Entry: 2}

func promptNoTurnTook(t *testing.T) (*harness, string) {
	t.Helper()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(askedDelivery)
	sent := h.wantPrompts(1)[0]
	h.advance(testRPC)
	if p := h.pending(); p.ID != askedDelivery.ID || !p.ConfirmedAt.IsZero() {
		t.Fatalf("pending after the wait for the turn ran out = %+v, want %s waiting, unconfirmed", p, askedDelivery.ID)
	}
	return h, sent.Message
}

func TestAnAskIsAnsweredNothingWhereTheDaemonWouldNotSendTheTaskNow(t *testing.T) {
	t.Run("the wait for the prompt's turn is armed", func(t *testing.T) {
		h := newHarness(t)
		h.reach(StateReady)
		h.must(askedDelivery)
		h.wantPrompts(1)
		if asked, err := h.m.AskTask(h.ctx, h.claim(), askedDelivery.Generation, askedDelivery.Phase, nil); err != nil || asked != (AskedTask{}) {
			t.Fatalf("AskTask = %+v, %v; want nothing while the prompt's turn may still start", asked, err)
		}
	})
	t.Run("the claim is in a turn", func(t *testing.T) {
		h, _ := promptNoTurnTook(t)
		h.must(StreamTurnStart{Claim: h.token})
		if asked, err := h.m.AskTask(h.ctx, h.claim(), askedDelivery.Generation, askedDelivery.Phase, nil); err != nil || asked != (AskedTask{}) {
			t.Fatalf("AskTask = %+v, %v; want nothing in a turn", asked, err)
		}
	})
}

func TestAnAskWhoseRequestIsDoneIsAnsweredNothingAndLeavesNoMark(t *testing.T) {
	t.Run("the turn that names no delivery", func(t *testing.T) {
		h, _ := promptNoTurnTook(t)
		if asked, err := h.m.AskTask(h.ctx, h.claim(), askedDelivery.Generation, askedDelivery.Phase, func() bool { return true }); err != nil || asked != (AskedTask{}) {
			t.Fatalf("AskTask of a gone asker = %+v, %v; want nothing", asked, err)
		}
		h.must(StreamTurnStart{Claim: h.token})
		if err := h.handle(StreamTurnEnd{Claim: h.token}); err != nil {
			t.Fatalf("end the turn: %v", err)
		}
		if p := h.claim().Pending; p == nil || p.ID != askedDelivery.ID {
			t.Fatalf("the claim holds %+v once a turn that names no delivery ended, want %s still pending: no ask's mark took the turn", p, askedDelivery.ID)
		}
	})
}
