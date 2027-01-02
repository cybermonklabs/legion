package supervise

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
)

func TestAFreshClaimsFirstTurnIsCreditedTheTaskTheDaemonHasNotSentYet(t *testing.T) {
	t.Parallel()
	h := newBareHarness(t)
	_ = uint64(0)
	h.store.PutClaim(h.ctx, queuedClaim())
	h.start(queuedClaim())
	h.reach(StateReady)

	h.conns.Remove(h.token)
	generation = 7

	h.must(StreamTurnStart{Claim: testToken})

	if run := h.claim().ServingRun(); run != 7 {
		t.Fatalf("the claim serves run %d during its first turn, want the run of the task it holds, 7", run)
	}

	issuePhase = phase.Reviewing
	h.conns.Register(h.token, h.conn)
	h.must(StreamTurnEnd{Claim: testToken})

}
