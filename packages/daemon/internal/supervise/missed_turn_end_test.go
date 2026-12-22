package supervise

import (
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestAMissedEndAfterAnOwnStartRetriesThePhaseTaskWhenTheAgentIsIdle(t *testing.T) {
	t.Parallel()

	t.Run("the sweep reconciles the idle agent with the unread task", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.reach(StateReady)

		// A phase task for entry 2 of a worker that served entry 1. The agent is in a turn of
		// its own and answers busy.
		h.conn.SetStreaming(true)
		h.conn.FailPrompt(busyRefusal())
		h.must(RequestDeliver{Claim: testToken, Task: "the phase task", Phase: phase.Implementing, Generation: 7, Entry: 2})
		h.wantPrompts(1)
		h.wantState(StateWorking)
		task := h.pending().ID

		// The agent's own start arrives — no delivery id — and clears busyTurn.
		h.advance(time.Minute)
		h.must(StreamTurnStart{Claim: testToken})
		if busy, _ := h.marks(); busy {
			t.Fatal("busyTurn should be cleared after the own start")
		}

		// The agent_end is never read. The sweep asks and finds the agent idle.
		h.conn.SetStreaming(false)
		h.conn.FailPrompt(nil)
		h.observe(runtime.Alive)

		// A second send under the same delivery id, and the claim is idle.
		sent := h.wantPrompts(2)
		if sent[1].DeliveryID != task {
			t.Fatalf("the second send's delivery id = %s, want the same %s", sent[1].DeliveryID, task)
		}
		h.wantState(StateIdle)

		// No confirmation until the task's own start.
		if p := h.pending(); !p.ConfirmedAt.IsZero() {
			t.Fatal("the task should not be confirmed until its own start")
		}

		h.must(StreamTurnStart{Claim: testToken, DeliveryID: task})
		if p := h.pending(); p.ConfirmedAt.IsZero() {
			t.Fatal("the task should be confirmed after its own start")
		}
	})

	for _, first := range []struct {
		name string
		err  error
	}{
		{name: "streaming"},
		{name: "unanswered", err: errors.New("the shim did not answer get_state in time")},
	} {
		t.Run(first.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			h.reach(StateReady)
			h.conn.SetStreaming(true)
			h.conn.FailPrompt(busyRefusal())
			h.must(RequestDeliver{Claim: testToken, Task: "the phase task", Phase: phase.Implementing, Generation: 7, Entry: 2})
			task := h.wantPrompts(1)[0].DeliveryID
			h.wantState(StateWorking)
			h.must(StreamTurnStart{Claim: testToken})

			h.conn.FailGetState(first.err)
			h.observe(runtime.Alive)
			if !t.Run("keeps_the_task_held", func(t *testing.T) {
				if got := h.state(); got != StateWorking {
					t.Fatalf("state = %s, want working", got)
				}
				if sent := h.conn.Prompts(); len(sent) != 1 {
					t.Fatalf("sends while held = %d, want one", len(sent))
				}
			}) {
				return
			}

			h.conn.FailGetState(nil)
			h.conn.SetStreaming(false)
			h.conn.FailPrompt(nil)
			h.observe(runtime.Alive)
			if sent := h.wantPrompts(2)[1]; sent.DeliveryID != task {
				t.Fatalf("the second send's delivery id = %s, want the same %s", sent.DeliveryID, task)
			}
			h.wantState(StateIdle)
		})
	}

	t.Run("a restored claim retries after its first sweep finds it streaming", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.reach(StateReady)
		h.conn.SetStreaming(true)
		h.conn.FailPrompt(busyRefusal())
		h.must(RequestDeliver{Claim: testToken, Task: "the phase task", Phase: phase.Implementing, Generation: 7, Entry: 2})
		task := h.wantPrompts(1)[0].DeliveryID
		h.must(StreamTurnStart{Claim: testToken})
		h.restart()
		h.wantState(StateWorking)
		h.observe(runtime.Alive)
		h.wantState(StateWorking)
		h.wantPrompts(1)
		if _, askFirst := h.marks(); askFirst {
			t.Fatal("the streaming answer did not disarm the restored turn question")
		}

		h.conn.SetStreaming(false)
		h.conn.FailPrompt(nil)
		h.observe(runtime.Alive)
		if sent := h.wantPrompts(2)[1]; sent.DeliveryID != task {
			t.Fatalf("the second send's delivery id = %s, want the same %s", sent.DeliveryID, task)
		}
		h.wantState(StateIdle)
	})

	t.Run("a delivered end still retries", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.reach(StateReady)
		h.conn.SetStreaming(true)
		h.conn.FailPrompt(busyRefusal())
		h.must(RequestDeliver{Claim: testToken, Task: "the phase task", Phase: phase.Implementing, Generation: 7, Entry: 2})
		h.wantPrompts(1)
		h.wantState(StateWorking)
		task := h.pending().ID
		h.must(StreamTurnStart{Claim: testToken})

		// The turn's own end IS delivered — the existing path.
		h.conn.FailPrompt(nil)
		h.conn.SetStreaming(false)
		h.mustQuiet(StreamTurnEnd{Claim: testToken})
		sent := h.wantPrompts(2)
		if sent[1].DeliveryID != task {
			t.Fatalf("the send after the turn ended = %s, want the same %s", sent[1].DeliveryID, task)
		}
		h.wantState(StateIdle)
	})

	t.Run("the no-start idle-sweep case still retries", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.reach(StateReady)
		h.conn.SetStreaming(true)
		h.conn.FailPrompt(busyRefusal())
		h.must(RequestDeliver{Claim: testToken, Task: "the phase task", Phase: phase.Implementing, Generation: 7, Entry: 2})
		h.wantPrompts(1)
		h.wantState(StateWorking)
		task := h.pending().ID

		// No own start arrives. The sweep asks and finds the agent idle.
		h.conn.SetStreaming(false)
		h.conn.FailPrompt(nil)
		h.observe(runtime.Alive)
		sent := h.wantPrompts(2)
		if sent[1].DeliveryID != task {
			t.Fatalf("the send at the sweep's end = %s, want the same %s", sent[1].DeliveryID, task)
		}
		h.wantState(StateIdle)
	})

	t.Run("suspend and resume with a new connection racing an own turn", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.reach(StateReady)

		// Phase task refused busy.
		h.conn.SetStreaming(true)
		h.conn.FailPrompt(busyRefusal())
		h.must(RequestDeliver{Claim: testToken, Task: "the phase task", Phase: phase.Implementing, Generation: 7, Entry: 2})
		h.wantPrompts(1)
		h.wantState(StateWorking)
		task := h.pending().ID

		// Suspension held for the turn's end.
		if err := h.handle(RequestSuspend{Claim: testToken, By: SuspendedByOperator}); !errors.Is(err, ErrSuspendHeld) {
			t.Fatalf("suspend mid-turn returned %v, want ErrSuspendHeld", err)
		}

		// The agent's own start clears busyTurn.
		h.must(StreamTurnStart{Claim: testToken})

		// The turn ends — the held suspension takes effect.
		h.conn.SetStreaming(false)
		h.mustQuiet(StreamTurnEnd{Claim: testToken})
		h.wantState(StateSuspended)

		// Resume with a new connection. The Envoy turn races: the agent is busy.
		h.must(RequestResume{Claim: testToken, By: SuspendedByOperator})
		h.wantState(StateLaunching)
		conn2 := fake.NewConn()
		h.conns.Register(testToken, conn2)
		conn2.SetStreaming(true)
		conn2.FailPrompt(busyRefusal())
		h.must(StreamHello{Claim: testToken, Generation: h.generation()})
		h.register()
		h.ready()
		// The task is sent on the new connection and refused busy.
		h.wantState(StateWorking)
		sent := conn2.Prompts()
		if len(sent) != 1 || sent[0].DeliveryID != task {
			t.Fatalf("sends after ready = %d (%+v), want one with the task %s", len(sent), sent, task)
		}

		// The agent's own start clears busyTurn on the new connection.
		h.must(StreamTurnStart{Claim: testToken})
		if busy, _ := h.marks(); busy {
			t.Fatal("busyTurn should be cleared after the own start on the new connection")
		}

		// Miss the end. Find the agent idle.
		conn2.SetStreaming(false)
		conn2.FailPrompt(nil)
		h.observe(runtime.Alive)

		// The same delivery id is retried.
		sent = conn2.Prompts()
		if len(sent) != 2 || sent[1].DeliveryID != task {
			t.Fatalf("sends after the idle sweep = %d (%+v), want two, the second with the task %s", len(sent), sent, task)
		}
		h.wantState(StateIdle)
	})

	t.Run("own start before the busy refusal", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.reach(StateReady)

		// The send is gated; the agent's own start arrives while the send is in flight.
		gated := newGatedConn()
		gated.SetStreaming(true)
		gated.FailPrompt(busyRefusal())
		h.conns.Register(testToken, gated)
		if err := h.m.Handle(h.ctx, RequestDeliver{Claim: testToken, Task: "the phase task", Phase: phase.Implementing, Generation: 7, Entry: 2}); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "the send", gated.entered)
		if err := h.m.Handle(h.ctx, StreamTurnStart{Claim: testToken}); err != nil {
			t.Fatal(err)
		}
		for range 4 {
			gated.release <- struct{}{}
		}
		testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
		h.wantState(StateWorking)
		task := h.pending().ID
		if p := h.pending(); !p.ConfirmedAt.IsZero() {
			t.Fatal("the task should not be confirmed before its own start")
		}
		if sent := gated.Prompts(); len(sent) != 1 {
			t.Fatalf("sends = %d, want one (the busy-refused send)", len(sent))
		}

		// Miss the end. Find the agent idle.
		gated.SetStreaming(false)
		gated.FailPrompt(nil)
		for range 4 {
			gated.release <- struct{}{}
		}
		h.observe(runtime.Alive)
		sent := gated.Prompts()
		if len(sent) != 2 || sent[1].DeliveryID != task {
			t.Fatalf("sends after the idle sweep = %d (%+v), want two, the second with the task %s", len(sent), sent, task)
		}
		h.wantState(StateIdle)
	})

	t.Run("task queued during an own turn with a missed end", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.reach(StateReady)
		h.conn.SetStreaming(true)
		h.must(StreamTurnStart{Claim: testToken})
		h.wantState(StateWorking)

		// A phase task is queued while the agent is in its own turn.
		h.must(RequestDeliver{Claim: testToken, Task: "the phase task", Phase: phase.Implementing, Generation: 7, Entry: 2})
		h.wantPrompts(0)
		task := h.pending().ID

		h.observe(runtime.Alive)
		if !t.Run("keeps_the_queued_task_held", func(t *testing.T) {
			if got := h.state(); got != StateWorking {
				t.Fatalf("state = %s, want working", got)
			}
			if sent := h.conn.Prompts(); len(sent) != 0 {
				t.Fatalf("sends while streaming = %d, want none", len(sent))
			}
		}) {
			return
		}

		// The end is missed. Find the agent idle.
		h.conn.SetStreaming(false)
		h.conn.FailPrompt(nil)
		h.observe(runtime.Alive)
		sent := h.wantPrompts(1)
		if sent[0].DeliveryID != task {
			t.Fatalf("sent delivery %s, want %s", sent[0].DeliveryID, task)
		}
		h.wantState(StateIdle)
	})

	t.Run("held suspension applied through the missed end", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.reach(StateReady)
		h.conn.SetStreaming(true)
		h.conn.FailPrompt(busyRefusal())
		h.must(RequestDeliver{Claim: testToken, Task: "the phase task", Phase: phase.Implementing, Generation: 7, Entry: 2})
		h.wantPrompts(1)
		h.wantState(StateWorking)

		// The agent's own start clears busyTurn.
		h.must(StreamTurnStart{Claim: testToken})

		// Suspension held for the turn's end.
		if err := h.handle(RequestSuspend{Claim: testToken, By: SuspendedByOperator}); !errors.Is(err, ErrSuspendHeld) {
			t.Fatalf("suspend mid-turn returned %v, want ErrSuspendHeld", err)
		}

		// The end is missed. The sweep finds the agent idle — turnEnded applies the held suspension.
		h.conn.SetStreaming(false)
		h.conn.FailPrompt(nil)
		h.observe(runtime.Alive)
		h.wantState(StateSuspended)
		h.wantPrompts(1)
	})
}
