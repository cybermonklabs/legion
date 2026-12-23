package supervise

import (
	"context"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
)

// A completion made in a turn a message started, before the claim's phase task was ever put to the
// agent, is credited to that task's run; once the issue has left the phase the task was queued
// for, the task is retired and never delivered after the work it names is done.
func TestAFreshClaimsFirstTurnIsCreditedTheTaskTheDaemonHasNotSentYet(t *testing.T) {
	t.Parallel()
	h := newBareHarness(t)
	issuePhase := phase.Testing
	generation := uint64(0)
	h.deps.StepStands = func(_ context.Context, _ Claim, d Delivery) (bool, error) {
		return d.Phase == issuePhase && d.Generation == generation, nil
	}
	h.store.PutClaim(h.ctx, queuedClaim())
	h.start(queuedClaim())
	h.reach(StateReady)

	h.conns.Remove(h.token)
	generation = 7
	h.must(RequestDeliver{Claim: testToken, Task: "test the branch", Phase: issuePhase, Generation: 7})
	sent := len(h.prompts())
	if p := h.pending(); p.Prompted {
		t.Fatalf("pending %+v, want a task the daemon has not put to the agent", p)
	}

	h.must(StreamTurnStart{Claim: testToken})

	if run := h.claim().ServingRun(); run != 7 {
		t.Fatalf("the claim serves run %d during its first turn, want the run of the task it holds, 7", run)
	}

	issuePhase = phase.Reviewing
	h.conns.Register(h.token, h.conn)
	h.must(StreamTurnEnd{Claim: testToken})

	if p := h.claim().Pending; p != nil {
		t.Fatalf("the claim still holds %+v, want the completed phase's task retired", p)
	}
	if stored := h.store.load(testToken); stored.Pending != nil {
		t.Fatalf("the store still holds %+v, want the task retired durably", stored.Pending)
	}
	if got := h.prompts(); len(got) != sent {
		t.Fatalf("the task was sent after its work was reported: prompts %+v", got[sent:])
	}
}
