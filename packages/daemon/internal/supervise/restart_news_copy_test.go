package supervise

import (
	"bytes"
	"slices"
	"testing"
)

// The copy of the news a publication carried is written where the listener stores its message
// (taskPublished, Delivery.Carried), beside the message's event id, and the row is the one record
// of that message that outlasts the daemon: a daemon restarted before the agent takes the card
// reads from it that the message stands (publicationStands), so it publishes nothing again, and
// what that message told. The card the shim's backlog then replays is the take, which credits
// that copy, and the clean end of the turn that took it makes the credit final. Without the copy
// the take would credit nothing of the news the agent read, and the news would be told again.
func TestARestartKeepsANewsPublicationAndItsTakeCreditsWhatItCarried(t *testing.T) {
	t.Parallel()
	answer := &designNewsAnswer{task: queuedTask, news: []byte(queuedNews)}
	h := newsHarness(t, answer)
	h.reach(StateReady)
	h.must(newsStart("outbox:46", 46))
	sent := h.wantPrompts(1)[0]
	if stored, ok := h.store.delivery(testToken); !ok || stored.EventID == "" || !bytes.Equal(stored.Carried, []byte(queuedNews)) {
		t.Fatalf("stored delivery after the publication = %+v (held %t), want its message's event id and the news it carried", stored, ok)
	}

	h.restart()
	h.connect()
	h.wantPrompts(1)
	h.must(StreamTurnStart{Claim: testToken})
	h.take()

	h.wantState(StateWorking)
	stored, ok := h.store.delivery(testToken)
	if !ok || stored.ID != sent.DeliveryID || stored.ConfirmedAt.IsZero() || !bytes.Equal(stored.Carried, []byte(queuedNews)) {
		t.Fatalf("stored delivery after the take = %+v (held %t), want %s taken, crediting the news its message carried",
			stored, ok, sent.DeliveryID)
	}
	h.must(StreamTurnEnd{Claim: testToken})
	log := h.store.deliveryLog()
	if ran, retired := slices.Index(log, "ran "+sent.DeliveryID), slices.Index(log, "retire "+sent.DeliveryID); ran < 0 || retired < ran {
		t.Fatalf("delivery writes %v, want the clean end to mark %s ran, making its credit final, before retiring it", log, sent.DeliveryID)
	}
	h.wantPrompts(1)
}
