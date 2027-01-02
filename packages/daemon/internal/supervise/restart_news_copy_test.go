package supervise

import (
	"testing"
)

func TestARestartTakesTheTurnOfAnAcknowledgedNewsPromptForItsTask(t *testing.T) {
	t.Parallel()
	answer := &designNewsAnswer{task: queuedTask, news: []byte(queuedNews)}
	h := newsHarness(t, answer)
	h.reach(StateReady)

	h.restart()
	h.conn.SetStreaming(true)
	h.must(RequestReady{Claim: testToken, Generation: h.generation(), Session: session})

	h.wantState(StateWorking)
}
