package supervise

import (
	"errors"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A running claim that records no agent takes the start's agent as that session's once the agent has
// acknowledged the prompt of its task (acked), not before the prompt runs: a prompt the agent
// refuses records nothing, so the agent is never recorded for a task that reached no
// session. The control, an acknowledged prompt, records it. The fault: the agent was recorded before
// the prompt went out, so a refused send left it recorded for a task the session never saw.
func TestTheAgentIsRecordedOnlyOnceThePromptIsAcknowledged(t *testing.T) {
	t.Parallel()
	task := RequestDeliver{Claim: testToken, ID: "outbox:30", Task: "carry the work on", Phase: phase.Implementing,
		Generation: 1, Agent: keyAgentB}

	t.Run("a refused prompt records no agent", func(t *testing.T) {
		h := newBareHarness(t)
		if _, err := h.store.PutClaim(h.ctx, queuedClaim()); err != nil {
			t.Fatal(err)
		}
		h.start(queuedClaim())
		h.reach(StateReady)
		h.conn.FailPrompt(errors.New("the agent refused the prompt"))
		_ = h.handle(task)
		h.wantPrompts(1)
		if got := h.claim(); got.SessionAgent != "" {
			t.Fatalf("after a refused prompt the claim records agent %q, want none", got.SessionAgent)
		}
		if stored := h.store.load(h.token); stored.SessionAgent != "" {
			t.Fatalf("the store holds agent %q after a refused prompt, want none", stored.SessionAgent)
		}
	})

	t.Run("control: an acknowledged prompt records the agent", func(t *testing.T) {
		h := newBareHarness(t)
		if _, err := h.store.PutClaim(h.ctx, queuedClaim()); err != nil {
			t.Fatal(err)
		}
		h.start(queuedClaim())
		h.reach(StateReady)
		h.must(task)
		h.wantPrompts(1)
		if got := h.claim(); got.SessionAgent != keyAgentB {
			t.Fatalf("after the acknowledged prompt the claim records agent %q, want %q", got.SessionAgent, keyAgentB)
		}
		if stored := h.store.load(h.token); stored.SessionAgent != keyAgentB {
			t.Fatalf("the store holds agent %q after the acknowledged prompt, want %q", stored.SessionAgent, keyAgentB)
		}
	})

	t.Run("an acknowledgement after its turn started records the agent", func(t *testing.T) {
		h := newBareHarness(t)
		if _, err := h.store.PutClaim(h.ctx, queuedClaim()); err != nil {
			t.Fatal(err)
		}
		h.start(queuedClaim())
		h.reach(StateReady)
		gated := newGatedConn()
		h.conns.Register(testToken, gated)
		if err := h.m.Handle(h.ctx, task); err != nil {
			t.Fatalf("deliver the task: %v", err)
		}
		waitFor(t, "the send", gated.entered)
		// The task's turn starts while the send is still in flight, so it confirms the task before
		// the acknowledgement reaches the machine (ackedInTurn, the turn-first order).
		if err := h.m.Handle(h.ctx, StreamTurnStart{Claim: testToken}); err != nil {
			t.Fatalf("start the task's turn: %v", err)
		}
		if p := h.pending(); p.ConfirmedAt.IsZero() {
			t.Fatalf("the task after the turn started with the send in flight = %+v, want it confirmed", p)
		}
		gated.release <- struct{}{}
		testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
		if got := h.claim(); got.SessionAgent != keyAgentB {
			t.Fatalf("after the turn-first acknowledgement the claim records agent %q, want %q", got.SessionAgent, keyAgentB)
		}
		if stored := h.store.load(h.token); stored.SessionAgent != keyAgentB {
			t.Fatalf("the store holds agent %q after the turn-first acknowledgement, want %q", stored.SessionAgent, keyAgentB)
		}
	})

	t.Run("an acknowledgement after its turn ended records the agent", func(t *testing.T) {
		h := newBareHarness(t)
		if _, err := h.store.PutClaim(h.ctx, queuedClaim()); err != nil {
			t.Fatal(err)
		}
		h.start(queuedClaim())
		h.reach(StateReady)
		gated := newGatedConn()
		h.conns.Register(testToken, gated)
		if err := h.m.Handle(h.ctx, task); err != nil {
			t.Fatalf("deliver the task: %v", err)
		}
		waitFor(t, "the send", gated.entered)
		// The task's turn starts and ends before the acknowledgement reaches the machine; settle keeps
		// the task pending with its confirmation while the send is in flight (acked's confirmed branch).
		for _, ev := range []Event{StreamTurnStart{Claim: testToken}, StreamTurnEnd{Claim: testToken}} {
			if err := h.m.Handle(h.ctx, ev); err != nil {
				t.Fatalf("handle %T: %v", ev, err)
			}
		}
		gated.release <- struct{}{}
		testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
		if got := h.claim(); got.SessionAgent != keyAgentB {
			t.Fatalf("after the acknowledgement that followed its turn the claim records agent %q, want %q", got.SessionAgent, keyAgentB)
		}
		if stored := h.store.load(h.token); stored.SessionAgent != keyAgentB {
			t.Fatalf("the store holds agent %q, want %q", stored.SessionAgent, keyAgentB)
		}
	})

	t.Run("a prompt result before the acknowledgement records the agent", func(t *testing.T) {
		h := newBareHarness(t)
		if _, err := h.store.PutClaim(h.ctx, queuedClaim()); err != nil {
			t.Fatal(err)
		}
		h.start(queuedClaim())
		h.reach(StateReady)
		gated := newGatedConn()
		h.conns.Register(testToken, gated)
		if err := h.m.Handle(h.ctx, task); err != nil {
			t.Fatalf("deliver the task: %v", err)
		}
		sent := waitFor(t, "the send", gated.entered)
		// The prompt's result reaches the machine before the acknowledgement, which fenceOutcome then
		// drops; promptResulted records the agent instead.
		if err := h.m.Handle(h.ctx, StreamPromptResult{Claim: testToken, DeliveryID: sent, AgentInvoked: true}); err != nil {
			t.Fatalf("the prompt result: %v", err)
		}
		if got := h.claim(); got.SessionAgent != keyAgentB {
			t.Fatalf("after the prompt result the claim records agent %q, want %q", got.SessionAgent, keyAgentB)
		}
		gated.release <- struct{}{}
		testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
		if stored := h.store.load(h.token); stored.SessionAgent != keyAgentB {
			t.Fatalf("the store holds agent %q after the prompt result, want %q", stored.SessionAgent, keyAgentB)
		}
	})

	t.Run("a prompt result with a provider error records the agent", func(t *testing.T) {
		h := newBareHarness(t)
		if _, err := h.store.PutClaim(h.ctx, queuedClaim()); err != nil {
			t.Fatal(err)
		}
		h.start(queuedClaim())
		h.reach(StateReady)
		gated := newGatedConn()
		h.conns.Register(testToken, gated)
		if err := h.m.Handle(h.ctx, task); err != nil {
			t.Fatalf("deliver the task: %v", err)
		}
		sent := waitFor(t, "the send", gated.entered)
		// The result reaches the machine before the acknowledgement and ends in a provider error that
		// keeps the task owed; promptResulted records the agent before that error return, since the turn
		// ran in the session.
		if err := h.m.Handle(h.ctx, StreamPromptResult{Claim: testToken, DeliveryID: sent, AgentInvoked: true, Error: "overloaded_error", HTTPStatus: 529}); err != nil {
			t.Fatalf("the prompt result with a provider error: %v", err)
		}
		if got := h.claim(); got.SessionAgent != keyAgentB {
			t.Fatalf("after the provider-error result the claim records agent %q, want %q", got.SessionAgent, keyAgentB)
		}
		gated.release <- struct{}{}
		testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
		if stored := h.store.load(h.token); stored.SessionAgent != keyAgentB {
			t.Fatalf("the store holds agent %q after the provider-error result, want %q", stored.SessionAgent, keyAgentB)
		}
	})
}
