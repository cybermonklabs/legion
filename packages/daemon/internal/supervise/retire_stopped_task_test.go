package supervise

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

func TestRetiringAStoppedPhasesTaskLeavesNothingOfItToSend(t *testing.T) {
	t.Parallel()
	restored := fixture(StateReady)
	restored.Pending.Phase, restored.Pending.Generation, restored.Pending.Entry = phase.Implementing, restored.Generation, 3
	h := newHarnessOf(t, restored)
	if err := h.store.PutDelivery(h.ctx, testToken, *restored.Pending); err != nil {
		t.Fatalf("seed the restored delivery: %v", err)
	}
	h.deps.StepStands = func(context.Context, Claim, Delivery) (bool, error) { return true, nil }
	h.start(restored)

	for _, other := range []struct {
		name       string
		phase      phase.Phase
		generation uint64
		entry      int64
	}{
		{name: "another phase", phase: phase.Reviewing, generation: restored.Generation, entry: 3},
		{name: "another run", phase: phase.Implementing, generation: restored.Generation + 1, entry: 3},
		{name: "a later entry than the stop names", phase: phase.Implementing, generation: restored.Generation, entry: 2},
	} {
		retired, err := h.m.RetireStoppedTask(h.ctx, other.phase, other.generation, other.entry)
		if err != nil || retired || h.m.Claim().Pending == nil {
			t.Fatalf("a retirement of %s = %t, %v, pending %+v; want the task left where it is", other.name, retired, err, h.m.Claim().Pending)
		}
	}

	retired, err := h.m.RetireStoppedTask(h.ctx, phase.Implementing, restored.Generation, 3)
	if err != nil || !retired {
		t.Fatalf("the retirement of the stopped phase's task = %t, %v; want it retired", retired, err)
	}
	if p := h.m.Claim().Pending; p != nil {
		t.Fatalf("the stopped phase's task is still pending as %+v", p)
	}

	h.conns.Register(testToken, h.conn)
	h.must(RequestReady{Claim: testToken, Generation: restored.Generation, Session: session})
	h.wantPrompts(0)

	h.must(RequestDeliver{Claim: testToken, Task: "carry the implementation on after the wait", ID: "outbox:9",
		Phase: phase.Implementing, Generation: restored.Generation, Entry: 4})
	if sent := h.wantPrompts(1)[0]; !strings.Contains(sent.Message, "carry the implementation on after the wait") {
		t.Fatalf("prompt after the return = %+v, want the return's own task", sent)
	}
}

func TestAHeldTaskEndsTheHoldItTookThoughATakeBackTookItBack(t *testing.T) {
	t.Parallel()
	restored := fixture(StateReady)
	restored.Pending.Phase, restored.Pending.Generation, restored.Pending.Entry = phase.Implementing, restored.Generation, 3
	h := newHarnessOf(t, restored)
	if err := h.store.PutDelivery(h.ctx, testToken, *restored.Pending); err != nil {
		t.Fatalf("seed the restored delivery: %v", err)
	}
	h.deps.StepStands = func(context.Context, Claim, Delivery) (bool, error) { return true, nil }
	var held, ended []string
	h.deps.DeliveryWaits = func(_ Claim, _ bool, source string) error {
		held = append(held, source)
		return wait.Errorf("the pod lacks the recorded review commits")
	}
	h.deps.DeliveryHoldEnds = func(_ Claim, source string) { ended = append(ended, source) }
	h.start(restored)
	h.conns.Register(testToken, h.conn)
	h.must(RequestReady{Claim: testToken, Generation: restored.Generation, Session: session})
	h.wantPrompts(0)
	if len(held) == 0 {
		t.Fatal("the ready claim's task was never asked whether it waits for its pod")
	}

	before := h.m.Claim().Pending.ID
	h.m.mu.Lock()
	err := h.m.takeBackPending(h.ctx, taskRead)
	h.m.mu.Unlock()
	if after := h.m.Claim().Pending.ID; err != nil || after != before {
		t.Fatalf("the take-back = %v and left the task as %s, want it under its own id %s", err, after, before)
	}
	retired, err := h.m.RetireStoppedTask(h.ctx, phase.Implementing, restored.Generation, 3)
	if err != nil || !retired {
		t.Fatalf("the retirement of the held task = %t, %v; want it retired", retired, err)
	}
	if len(ended) != 1 || !slices.Contains(held, ended[0]) {
		t.Fatalf("the retirement ended the holds %q, want one, of a source the task was held under (%q)", ended, held)
	}
}

func TestRetiringAStoppedPhasesTaskHoldsToTheBusyLateAndRelaunchRules(t *testing.T) {
	t.Parallel()
	const run, stoppedEntry = 5, 3
	stopped := RequestDeliver{Claim: testToken, Task: "implement the plan", ID: "outbox:3",
		Phase: phase.Implementing, Generation: run, Entry: stoppedEntry}
	returned := RequestDeliver{Claim: testToken, Task: "carry the implementation on after the wait", ID: "outbox:9",
		Phase: phase.Implementing, Generation: run, Entry: stoppedEntry + 1}
	retire := func(h *harness) {
		h.t.Helper()
		retired, err := h.m.RetireStoppedTask(h.ctx, phase.Implementing, run, stoppedEntry)
		if err != nil || !retired {
			h.t.Fatalf("the retirement of the stopped phase's task = %t, %v; want it retired", retired, err)
		}
	}
	turnBound := func(h *harness) bool {
		h.m.mu.Lock()
		defer h.m.mu.Unlock()
		_, armed := h.m.timers[TimerTurn]
		return armed
	}

	t.Run("a task on its way waits for its send", func(t *testing.T) {
		h := newHarness(t)
		h.reach(StateReady)
		gated := newGatedConn()
		h.conns.Register(testToken, gated)
		if err := h.m.Handle(h.ctx, stopped); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "the send", gated.entered)
		if retired, err := h.m.RetireStoppedTask(h.ctx, phase.Implementing, run, stoppedEntry); retired || !errors.Is(err, ErrTaskSending) {
			t.Fatalf("a retirement while the prompt is leaving = %t, %v; want ErrTaskSending", retired, err)
		}
		if p := h.pending(); p.ID != stopped.ID {
			t.Fatalf("pending while the prompt is leaving = %+v, want the stopped phase's task kept", p)
		}
		gated.release <- struct{}{}
		testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)

		retire(h)
		if p := h.claim().Pending; p != nil {
			t.Fatalf("the stopped phase's task is still pending as %+v", p)
		}
		if turnBound(h) {
			t.Fatal("the wait for the retired prompt's turn is still armed")
		}
	})

	t.Run("an acknowledged prompt whose turn has not started", func(t *testing.T) {
		h := newHarness(t)
		h.reach(StateReady)
		h.must(stopped)
		late := h.wantPrompts(1)[0].DeliveryID
		if !turnBound(h) {
			t.Fatal("the acknowledged prompt waits for its turn on nothing, want the bound armed")
		}

		retire(h)
		if p := h.claim().Pending; p != nil {
			t.Fatalf("the stopped phase's task is still pending as %+v", p)
		}
		if turnBound(h) {
			t.Fatal("the wait for the retired prompt's turn is still armed, which holds every later send")
		}
		if outstanding := h.outstanding(); len(outstanding) != 0 {
			t.Fatalf("prompts still waiting on a result after the retirement = %v, want none", outstanding)
		}

		h.conn.SetStreaming(true)
		h.conn.FailPrompt(busyRefusal())
		h.must(returned)
		h.wantPrompts(2)
		h.wantState(StateWorking)
		h.must(StreamTurnStart{Claim: testToken})
		if p := h.pending(); p.Task != returned.Task || !p.ConfirmedAt.IsZero() {
			t.Fatalf("pending in the retired prompt's turn = %+v, want the return's task waiting unconfirmed", p)
		}
		h.conn.FailPrompt(nil)
		h.conn.SetStreaming(false)
		h.mustQuiet(StreamTurnEnd{Claim: testToken})
		h.must(StreamPromptResult{Claim: testToken, DeliveryID: late, AgentInvoked: true})
		if sent := h.wantPrompts(3)[2]; sent.Message != returned.Task || sent.DeliveryID != h.pending().ID {
			t.Fatalf("sent after the retired prompt's turn = %+v, want the return's task under its pending id", sent)
		}
		if p := h.pending(); p.Task != returned.Task || !p.ConfirmedAt.IsZero() {
			t.Fatalf("pending after the retired prompt's result = %+v, want the return's task waiting for its own turn", p)
		}
	})

	t.Run("a task a busy answer holds", func(t *testing.T) {
		h := newHarness(t)
		h.reach(StateReady)
		h.conn.SetStreaming(true)
		h.conn.FailPrompt(busyRefusal())
		h.must(stopped)
		h.wantPrompts(1)
		h.wantState(StateWorking)

		retire(h)
		if p := h.claim().Pending; p != nil {
			t.Fatalf("the stopped phase's task is still pending as %+v", p)
		}
		h.wantState(StateWorking)
		h.must(StreamTurnStart{Claim: testToken})
		h.conn.FailPrompt(nil)
		h.conn.SetStreaming(false)
		h.mustQuiet(StreamTurnEnd{Claim: testToken})
		h.wantState(StateIdle)
		h.wantPrompts(1)
	})

	t.Run("a relaunch's record that still tells", func(t *testing.T) {
		h := newHarness(t)
		h.reach(StateReady)
		h.must(stopped)
		h.must(StreamTurnStart{Claim: testToken})
		h.reportActivity("subagent")
		h.observe(runtime.Gone)
		if p := h.pending(); !p.Interrupted || p.Phase != phase.Implementing {
			t.Fatalf("the relaunching claim holds %+v, want the stopped phase's task its death took back", p)
		}
		h.wantState(StateLaunching)
		h.connect()
		h.register()
		h.conns.Remove(testToken)
		h.ready()
		h.wantPrompts(1)
		ended := h.claim().EndedWork
		if !ended.Tells() || !ended.TaskTurn {
			t.Fatalf("the death recorded %+v, want an untold record of the task's turn", ended)
		}

		retire(h)
		p := h.pending()
		if !relaunchTask(p.ID) || p.Task != RelaunchSentence(ended) || p.Phase != "" {
			t.Fatalf("after the retirement the claim holds %+v, want the daemon's own delivery of the record", p)
		}
		if retired, err := h.m.RetireStoppedTask(h.ctx, phase.Implementing, run, stoppedEntry); err != nil || retired {
			t.Fatalf("the row's retry = %t, %v; want the record's delivery, which names no phase, left where it is", retired, err)
		}

		h.connect()
		if sent := h.wantPrompts(2)[1]; sent.DeliveryID != p.ID || sent.Message != RelaunchSentence(ended) {
			t.Fatalf("the relaunched claim was sent %+v, want the record's sentence alone under %s", sent, p.ID)
		}
		h.must(StreamTurnStart{Claim: testToken})
		h.wantEndedTold(true, p.ID, "once the sentence's turn began")
		h.must(StreamTurnEnd{Claim: testToken})

		h.must(returned)
		if sent := h.wantPrompts(3)[2]; sent.Message != returned.Task {
			t.Fatalf("prompt after the return = %+v, want the return's task alone", sent)
		}
	})
}
