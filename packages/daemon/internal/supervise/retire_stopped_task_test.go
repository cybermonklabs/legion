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

// The task of a phase the workflow stopped under its worker (a parent moved into
// awaiting_children) is retired, and nothing of it is sent afterwards: not to the agent a
// relaunch or a resume brings back during the wait, and not after the return puts the issue back
// in that same phase at the same run, where the phase fence holds a task of that phase again. A
// task of another phase, another run or a later entry is not this phase's work and stays; the
// return's own start, on an entry of its own, is delivered as any start is.
func TestRetiringAStoppedPhasesTaskLeavesNothingOfItToSend(t *testing.T) {
	t.Parallel()
	restored := fixture(StateReady)
	restored.Pending.Phase, restored.Pending.Generation, restored.Pending.Entry = phase.Implementing, restored.Generation, 3
	h := newHarnessOf(t, restored)
	restored.PluginContract = h.deps.PluginContract
	if err := h.store.PutDelivery(h.ctx, testToken, *restored.Pending); err != nil {
		t.Fatalf("seed the restored delivery: %v", err)
	}
	// The issue stands in implementing again, as it does after the return: the fence that drops a
	// task of a phase the issue has left holds this one.
	h.deps.StepStands = func(context.Context, Claim, Delivery) (bool, error) { return true, nil }
	// No agent is connected yet, so nothing is sent while the claim is built.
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

	// The relaunched agent connects and says it is ready: nothing of the stopped phase is
	// published.
	h.conns.Register(testToken, h.conn)
	h.must(RequestReady{Claim: testToken, Generation: restored.Generation, Session: session})
	h.wantPrompts(0)

	// The return's own start, on an entry of its own, reaches the worker.
	h.must(RequestDeliver{Claim: testToken, Task: "carry the implementation on after the wait", ID: "outbox:9",
		Phase: phase.Implementing, Generation: restored.Generation, Entry: 4})
	if sent := h.wantPrompts(1)[0]; !strings.Contains(sent.Message, "carry the implementation on after the wait") {
		t.Fatalf("published after the return = %+v, want the return's own task", sent)
	}
}

// A task the daemon holds for its pod (Deps.DeliveryWaits) is held under the machine's one hold
// source, and its retirement ends that same hold (Deps.DeliveryHoldEnds), though a take-back took
// the task back while it was held (takeBackPending): the hold lasts the task's life, so the
// daemon's record of what waits keeps no hold the machine no longer has. The take-back keeps the
// task's id (Delivery), so the hold's source never followed the id.
//
// The fault it guards: the machine named its hold by the task's id, so a take-back that gave the
// task a new id while it was held left a hold under the old id that no retirement ended, and it
// dated the claim's later held messages from the old task's moment.
func TestAHeldTaskEndsTheHoldItTookThoughATakeBackTookItBack(t *testing.T) {
	t.Parallel()
	restored := fixture(StateReady)
	restored.Pending.Phase, restored.Pending.Generation, restored.Pending.Entry = phase.Implementing, restored.Generation, 3
	h := newHarnessOf(t, restored)
	restored.PluginContract = h.deps.PluginContract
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

// The retirement of a stopped phase's task holds to the rules a standing publication, a turn that
// took the task and a relaunch's record keep, in each state those rules leave the task in. A task
// whose publish is still leaving waits for the send (ErrTaskSending) and goes once it has settled.
// A task published and not yet taken goes with the bound for its take, so the return's own start
// is published at once rather than held behind the retired publication, and a card of the retired
// task the agent takes later takes nothing: the return's task waits for its own card, and the end
// of the turn that read the retired card publishes nothing again. A task a turn has taken goes,
// and that turn runs on as no task's turn and its end publishes nothing. A task a death took back
// from its turn goes, and the record of that death, which the task would have carried in front of
// itself, is published alone, as at every drop of sendPending's; the return's own start then
// reaches the worker with nothing in front of it.
func TestRetiringAStoppedPhasesTaskHoldsToTheStandingTakenAndRelaunchRules(t *testing.T) {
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
		gate := h.tasks.holdPublishes()
		if err := h.m.Handle(h.ctx, stopped); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "the publish", gate.entered)
		if retired, err := h.m.RetireStoppedTask(h.ctx, phase.Implementing, run, stoppedEntry); retired || !errors.Is(err, ErrTaskSending) {
			t.Fatalf("a retirement while the publish is leaving = %t, %v; want ErrTaskSending", retired, err)
		}
		if p := h.pending(); p.ID != stopped.ID {
			t.Fatalf("pending while the publish is leaving = %+v, want the stopped phase's task kept", p)
		}
		gate.release <- struct{}{}
		testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)

		retire(h)
		if p := h.claim().Pending; p != nil {
			t.Fatalf("the stopped phase's task is still pending as %+v", p)
		}
		if turnBound(h) {
			t.Fatal("the bound for the retired task's take is still armed")
		}
	})

	t.Run("a published task no card has taken", func(t *testing.T) {
		h := newHarness(t)
		h.reach(StateReady)
		h.must(stopped)
		h.wantPrompts(1)
		retiredEvent := h.tasks.eventOf(stopped.ID)
		if !turnBound(h) {
			t.Fatal("the published task waits for its take on nothing, want the bound armed")
		}

		retire(h)
		if p := h.claim().Pending; p != nil {
			t.Fatalf("the stopped phase's task is still pending as %+v", p)
		}
		if turnBound(h) {
			t.Fatal("the bound for the retired task's take is still armed")
		}

		// The return's own start is published at once, behind nothing of the retired task.
		h.must(returned)
		if sent := h.wantPrompts(2)[1]; sent.Message != returned.Task || sent.DeliveryID != h.pending().ID {
			t.Fatalf("published after the retirement = %+v, want the return's task under its pending id", sent)
		}
		// The agent takes the retired task's card in a turn: that card takes nothing.
		h.must(StreamTurnStart{Claim: testToken})
		h.must(StreamCardTaken{Claim: testToken, EventID: retiredEvent})
		if p := h.pending(); p.Task != returned.Task || !p.ConfirmedAt.IsZero() {
			t.Fatalf("pending after the retired task's card = %+v, want the return's task waiting untaken", p)
		}
		h.must(StreamTurnEnd{Claim: testToken})
		h.wantPrompts(2)
		if p := h.pending(); p.Task != returned.Task || !p.ConfirmedAt.IsZero() {
			t.Fatalf("pending after the retired card's turn = %+v, want the return's task waiting for its own card", p)
		}
	})

	t.Run("a task a turn has taken", func(t *testing.T) {
		h := newHarness(t)
		h.reach(StateReady)
		h.must(stopped)
		h.wantPrompts(1)
		h.must(StreamTurnStart{Claim: testToken})
		h.take()
		h.wantState(StateWorking)

		retire(h)
		if p := h.claim().Pending; p != nil {
			t.Fatalf("the stopped phase's task is still pending as %+v", p)
		}
		// The claim keeps the turn that took the task; its end publishes nothing.
		h.wantState(StateWorking)
		h.must(StreamTurnEnd{Claim: testToken})
		h.wantState(StateIdle)
		h.wantPrompts(1)
	})

	t.Run("a relaunch's record that still tells", func(t *testing.T) {
		h := newHarness(t)
		h.reach(StateReady)
		h.must(stopped)
		h.must(StreamTurnStart{Claim: testToken})
		h.take()
		h.reportActivity("subagent")
		h.observe(runtime.Gone)
		if p := h.pending(); !p.Interrupted || p.Phase != phase.Implementing {
			t.Fatalf("the relaunching claim holds %+v, want the stopped phase's task its death took back", p)
		}
		// The relaunched process says it is ready while no connection carries a task to it, so
		// the task its death took back is held, and the ready queues no delivery of the record.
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

		// The connection comes back: the agent reads the record's sentence alone.
		h.connect()
		if sent := h.wantPrompts(2)[1]; sent.DeliveryID != p.ID || sent.Message != RelaunchSentence(ended) {
			t.Fatalf("the relaunched claim was published %+v, want the record's sentence alone under %s", sent, p.ID)
		}
		h.must(StreamTurnStart{Claim: testToken})
		h.take()
		h.wantEndedTold(true, p.ID, "once the agent took the sentence's card")
		h.must(StreamTurnEnd{Claim: testToken})

		// The return's own start reaches the worker with nothing in front of it: the record is told.
		h.must(returned)
		if sent := h.wantPrompts(3)[2]; sent.Message != returned.Task {
			t.Fatalf("published after the return = %+v, want the return's task alone", sent)
		}
	})
}
