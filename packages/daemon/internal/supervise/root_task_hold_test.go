package supervise

import (
	"context"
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
	c.Pending = &Delivery{ID: "delivery-root", Task: "a person decided on the tree", Generation: 2, QueuedAt: epoch}
	return c
}

// A root architect's held task is not published while its root has nobody to hear it, and the
// agent's own turn does not confirm it: nothing published this task, so no card of it can be
// taken, and the decisions it names are told by its confirmation, so a confirmation would tell
// and is published once the root has an architect to hear it again.
func TestAStreamingAgentDoesNotConfirmARootArchitectsHeldTask(t *testing.T) {
	t.Parallel()
	restored := restoredRootTask()
	h := newBareHarness(t)
	restored.PluginContract = h.deps.PluginContract
	h.token = rootToken
	hears := false
	h.deps.RootHears = func(_ context.Context, c Claim, d Delivery) (bool, error) {
		if c.Token != rootToken || d.Generation == 0 || d.Phase != "" {
			t.Errorf("RootHears asked about claim %s and delivery %+v, want only the root architect's task of a run", c.Token, d)
		}
		return hears, nil
	}
	if err := h.store.PutClaim(h.ctx, restored); err != nil {
		t.Fatal(err)
	}
	if err := h.store.PutDelivery(h.ctx, rootToken, *restored.Pending); err != nil {
		t.Fatalf("seed the restored delivery: %v", err)
	}
	h.conns.Register(rootToken, h.conn)
	h.start(restored)

	h.must(RequestReady{Claim: rootToken, Generation: restored.Generation, Session: session})

	h.wantPrompts(0)
	if p := h.pending(); !p.ConfirmedAt.IsZero() || !p.DeliveredAt.IsZero() {
		t.Fatalf("pending delivery = %+v, want the held task unsent and unconfirmed: the agent's turn is its own", p)
	}

	// The agent's own turn starts and ends. Neither confirms the task: nothing published it, so no
	// turn of the agent's own is its.
	h.must(StreamTurnStart{Claim: rootToken})
	if p := h.pending(); !p.ConfirmedAt.IsZero() {
		t.Fatalf("pending delivery = %+v after a turn the agent started itself, want it unconfirmed", p)
	}
	h.must(StreamTurnEnd{Claim: rootToken})
	if p := h.m.Claim().Pending; p == nil || !p.ConfirmedAt.IsZero() {
		t.Fatalf("pending delivery after the turn ended = %+v, want the held task still waiting: a task nobody sent is never retired", p)
	}
	h.wantPrompts(0)

	// The root runs again, and the task it held is published.
	hears = true
	h.must(RequestReady{Claim: rootToken, Generation: restored.Generation, Session: session})
	if sent := h.wantPrompts(1)[0]; sent.DeliveryID != restored.Pending.ID || sent.Message != restored.Pending.Task {
		t.Fatalf("published %+v, want the task held while the root had nobody to hear it", sent)
	}
}

// confirms no root architect's held task, however the machine came by it: a restored claim's task
// that nothing published has no card the agent could take, and only the take of the task's own
// card confirms it.
func TestAForeignTurnDoesNotConfirmARootArchitectsHeldTask(t *testing.T) {
	t.Parallel()
	restored := restoredRootTask()
	h := newBareHarness(t)
	h.token = rootToken
	h.deps.RootHears = func(context.Context, Claim, Delivery) (bool, error) { return false, nil }
	if err := h.store.PutClaim(h.ctx, restored); err != nil {
		t.Fatal(err)
	}
	if err := h.store.PutDelivery(h.ctx, rootToken, *restored.Pending); err != nil {
		t.Fatalf("seed the restored delivery: %v", err)
	}
	h.start(restored)

	// No connection yet, and the root has nobody to hear its task, so nothing is published when the
	// agent starts a turn of its own.
	h.must(StreamTurnStart{Claim: rootToken})

	h.wantState(StateWorking)
	if p := h.pending(); !p.ConfirmedAt.IsZero() {
		t.Fatalf("pending delivery = %+v, want the held task unconfirmed: the turn is the agent's own", p)
	}
	h.must(StreamTurnEnd{Claim: rootToken})
	if p := h.m.Claim().Pending; p == nil || !p.ConfirmedAt.IsZero() {
		t.Fatalf("pending delivery after the foreign turn = %+v, want the held task still waiting", p)
	}
	if stored := h.store.load(rootToken); stored.Pending == nil || !stored.Pending.ConfirmedAt.IsZero() {
		t.Fatalf("the store holds %+v, want the held task unconfirmed there too: a restart must not read it as served", stored.Pending)
	}
}
