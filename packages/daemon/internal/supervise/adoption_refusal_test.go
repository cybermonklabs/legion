package supervise

import (
	"context"
	"errors"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// A refused write of an observed turn rebuilds from the stored claim. The restarted send
// must not take the still-streaming foreign turn for a phase task the agent never received.
func TestARefusedAdoptionTurnWriteDoesNotConfirmAnUnsentPhaseTask(t *testing.T) {
	h, s := refusingHarness(t, queuedClaim(), func(h *harness) {
		h.deps.Identity = func(context.Context, claim.Role, string) (runtime.GitIdentity, error) {
			return runtime.GitIdentity{Name: "worker", Email: "worker@example.com"}, nil
		}
	})
	h.connectOrdered()
	h.reach(StateReady)
	h.conn.SetStreaming(true)
	s.refuseWhere(func(method string, c Claim) bool {
		return method == "PutClaim" && c.State == StateWorking
	})
	if err := h.handle(RequestDeliver{Claim: h.token, Task: "implement the plan", Phase: phase.Implementing, Generation: 5}); !errors.Is(err, s.err) {
		t.Fatalf("delivery returned %v, want refusal to record the active turn", err)
	}
	h.wantState(StateReady)
	if p := h.pending(); p.Prompted || !p.DeliveredAt.IsZero() || !p.ConfirmedAt.IsZero() {
		t.Fatalf("rebuilt pending task = %+v, want an unsent task", p)
	}

	s.refuseWhere(nil)
	h.advance(testProbe)
	h.observe(runtime.Alive)
	h.wantState(StateWorking)
	if p := h.pending(); !p.ConfirmedAt.IsZero() {
		t.Fatalf("the streaming foreign turn confirmed %s, which was never sent", p.ID)
	}
	h.wantPrompts(0)
	h.wantCalls("AdoptWorkingCopy", 0)

	h.conn.SetStreaming(false)
	h.mustQuiet(StreamTurnEnd{Claim: h.token})
	h.wantPrompts(1)
	h.wantCalls("AdoptWorkingCopy", 1)
}
