package supervise

import (
	"errors"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestTheAgentIsRecordedOnlyOnceTheTaskReachedItsSession(t *testing.T) {
	t.Parallel()
	task := RequestDeliver{Claim: testToken, ID: "outbox:30", Task: "carry the work on", Phase: phase.Implementing,
		Generation: 1, Agent: keyAgentB}
	readyHarness := func(t *testing.T) *harness {
		t.Helper()
		h := newBareHarness(t)
		if _, err := h.store.PutClaim(h.ctx, queuedClaim()); err != nil {
			t.Fatal(err)
		}
		h.start(queuedClaim())
		h.reach(StateReady)
		return h
	}
	wantAgent := func(t *testing.T, h *harness, after string) {
		t.Helper()
		if got := h.claim(); got.SessionAgent != keyAgentB {
			t.Fatalf("after %s the claim records agent %q, want %q", after, got.SessionAgent, keyAgentB)
		}
		if stored := h.store.load(h.token); stored.SessionAgent != keyAgentB {
			t.Fatalf("the store holds agent %q after %s, want %q", stored.SessionAgent, after, keyAgentB)
		}
	}
	takenInFlight := func(t *testing.T, h *harness, between ...Event) {
		t.Helper()
		gate := h.tasks.holdPublishes()
		h.tasks.storeNextAs("event-30")
		if err := h.m.Handle(h.ctx, task); err != nil {
			t.Fatalf("deliver the task: %v", err)
		}
		waitFor(t, "the publish", gate.entered)
		for _, ev := range append([]Event{StreamTurnStart{Claim: testToken}, StreamCardTaken{Claim: testToken, EventID: "event-30"}}, between...) {
			if err := h.m.Handle(h.ctx, ev); err != nil {
				t.Fatalf("handle %T: %v", ev, err)
			}
		}
		gate.release <- struct{}{}
		testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	}

	t.Run("a failed publish records no agent", func(t *testing.T) {
		h := readyHarness(t)
		h.tasks.answerWith(func(taskPublish) (string, error) { return "", errors.New("the listener refused the publish") })
		_ = h.handle(task)
		h.wantPrompts(1)
		if got := h.claim(); got.SessionAgent != "" {
			t.Fatalf("after a failed publish the claim records agent %q, want none", got.SessionAgent)
		}
		if stored := h.store.load(h.token); stored.SessionAgent != "" {
			t.Fatalf("the store holds agent %q after a failed publish, want none", stored.SessionAgent)
		}
	})

	t.Run("control: a stored publish records the agent", func(t *testing.T) {
		h := readyHarness(t)
		h.must(task)
		h.wantPrompts(1)
		wantAgent(t, h, "the stored publish")
	})

	t.Run("a take before the publish's answer records the agent", func(t *testing.T) {
		h := readyHarness(t)
		takenInFlight(t, h)
		if p := h.pending(); p.ConfirmedAt.IsZero() {
			t.Fatalf("the task after the publish's answer named the card already taken = %+v, want it taken", p)
		}
		wantAgent(t, h, "the take that came before the publish's answer")
	})

	t.Run("a take whose turn ended before the publish's answer records the agent", func(t *testing.T) {
		h := readyHarness(t)
		takenInFlight(t, h,
			StreamAnswered{Claim: testToken, Model: "anthropic/claude", StopReason: "stop", Generation: h.generation()},
			StreamTurnEnd{Claim: testToken})
		wantAgent(t, h, "the take whose turn ended before the publish's answer")
	})

	t.Run("a take whose turn ended in a provider error before the publish's answer records the agent", func(t *testing.T) {
		h := readyHarness(t)
		takenInFlight(t, h,
			StreamAnswered{Claim: testToken, Model: "anthropic/claude", StopReason: "error", Generation: h.generation()},
			StreamTurnEnd{Claim: testToken})
		if p := h.pending(); p.ID != task.ID || !p.ConfirmedAt.IsZero() {
			t.Fatalf("the task after the provider error = %+v, want %s kept, its take given back", p, task.ID)
		}
		wantAgent(t, h, "the take whose turn ended in a provider error")
	})
}
