package supervise

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

func restoredRootTask() Claim {
	c := rootClaim()
	c.State = StateReady
	c.Generation = 3
	c.Session, c.SessionFile = session, sessionFile
	c.Locator = &runtime.Locator{
		Runtime:     runtime.RuntimeTmux,
		Claim:       rootToken,
		Incarnation: "4242:77",
		Tmux:        &runtime.TmuxLocator{Window: "@1", Pane: "%1"},
	}
	c.DeliveredRows = []int64{7}
	return c
}

func TestAStreamingAgentDoesNotConfirmARootArchitectsHeldTask(t *testing.T) {
	t.Parallel()
	restored := restoredRootTask()
	h := newBareHarness(t)
	h.token = rootToken
	hears := false
	if _, err := h.store.PutClaim(h.ctx, restored); err != nil {
		t.Fatal(err)
	}
	h.conns.Register(rootToken, h.conn)
	h.conn.SetStreaming(true)
	h.start(restored)

	h.must(RequestReady{Claim: rootToken, Generation: restored.Generation, Session: session})

	h.must(StreamTurnStart{Claim: rootToken})
	h.conn.SetStreaming(false)
	h.must(StreamTurnEnd{Claim: rootToken})

	hears = true
	h.must(RequestReady{Claim: rootToken, Generation: restored.Generation, Session: session})
}

func TestAForeignTurnDoesNotConfirmARootArchitectsHeldTask(t *testing.T) {
	t.Parallel()
	restored := restoredRootTask()
	h := newBareHarness(t)
	h.token = rootToken
	if _, err := h.store.PutClaim(h.ctx, restored); err != nil {
		t.Fatal(err)
	}
	h.start(restored)

	h.must(StreamTurnStart{Claim: rootToken})

	h.wantState(StateWorking)
	h.must(StreamTurnEnd{Claim: rootToken})
}
