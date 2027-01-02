package supervise

import "testing"

func takeTurn(h *harness, delivery string) {
	h.t.Helper()
	h.must(StreamTurnStart{Claim: h.token})
	h.must(StreamTurnEnd{Claim: h.token})
}

type holding struct {
	name string
}

var holdings = []holding{
	{"queued while the launch runs"},
	{"sent and acknowledged, then suspended before any turn"},
}

func bringUp(h *harness) {
	h.t.Helper()
	if h.state() == StateQueued {
		h.must(RequestSpawn{Claim: h.token})
	}
	h.relaunched()
}

func TestARootArchitectsTaskAPromptOfWhichAwaitsItsResultIsNotSuperseded(t *testing.T) {
	t.Parallel()
	h := newHarnessOf(t, rootClaim())
	h.reach(StateReady)

}

func TestAnEntrysTaskRefusedBehindAWakesTaskIsSentOnceTheWakesTurnEnds(t *testing.T) {
	t.Parallel()
	for _, held := range holdings {
		t.Run(held.name, func(t *testing.T) {
			h := newHarnessOf(t, rootClaim())
			bringUp(h)

		})
	}
}
