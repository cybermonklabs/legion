package supervise

import (
	"bytes"
	"testing"
)

func TestARestartTakesTheTurnOfAnAcknowledgedNewsPromptForItsTask(t *testing.T) {
	t.Parallel()
	answer := &designNewsAnswer{task: queuedTask, news: []byte(queuedNews)}
	h := newsHarness(t, answer)
	h.reach(StateReady)
	h.must(newsStart("outbox:46", 46))
	sent := h.wantPrompts(1)[0]

	h.restart()
	h.conn.SetStreaming(true)
	h.must(RequestReady{Claim: testToken, Generation: h.generation(), Session: session})

	h.wantPrompts(1)
	h.wantState(StateWorking)
	stored, ok := h.store.delivery(testToken)
	if !ok || stored.ID != sent.DeliveryID || stored.ConfirmedAt.IsZero() || !bytes.Equal(stored.Carried, []byte(queuedNews)) {
		t.Fatalf("stored delivery after the booted daemon's question = %+v (held %t), want %s confirmed by the turn the agent is in, "+
			"carrying the news its acknowledged prompt carried", stored, ok, sent.DeliveryID)
	}
}
