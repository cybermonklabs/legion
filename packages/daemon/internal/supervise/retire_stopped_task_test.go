package supervise

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// Retiring an ended look clears the prompt's wait without interrupting a running turn.
// A late prompt result cannot take back the next look's task, and a claim that lost a process
// mid-task can still deliver its relaunch record when the ended task is gone.
func TestRetiringAnEndedLookKeepsTurnsAndRelaunchRecords(t *testing.T) {
	t.Parallel()
	opened := time.Now()
	firstLook := CheckLook{Look: 1, OpenedAt: opened}
	nextLook := CheckLook{Look: 2, OpenedAt: opened}
	first := RequestDeliver{Claim: testToken, Task: "Production check of LEGION-209 (look 1).",
		ID: "outbox:3", Generation: 5, CheckLook: firstLook, LookID: "LOOKID00000000000000000001"}
	next := RequestDeliver{Claim: testToken, Task: "Production check of LEGION-209 (look 2).",
		ID: "outbox:9", Generation: 5, CheckLook: nextLook, LookID: "LOOKID00000000000000000002"}
	readyForFirstLook := func(t *testing.T) (*harness, *lookFence) {
		t.Helper()
		h, fence := newLookHarness(t, queuedClaim())
		fence.open(firstLook, first.LookID)
		h.reach(StateReady)
		return h, fence
	}
	retire := func(h *harness, fence *lookFence) {
		h.t.Helper()
		fence.end()
		retired, err := h.m.RetireLookTask(h.ctx, firstLook, false)
		if err != nil || !retired {
			h.t.Fatalf("retiring look 1's task = %t, %v; want it retired", retired, err)
		}
	}

	t.Run("an acknowledged prompt whose turn has not started", func(t *testing.T) {
		h, fence := readyForFirstLook(t)
		h.must(first)
		late := h.wantPrompts(1)[0].DeliveryID
		if !h.armed(TimerTurn) {
			t.Fatal("the acknowledged prompt waits for its turn on nothing, want the bound armed")
		}

		retire(h, fence)
		if p := h.claim().Pending; p != nil {
			t.Fatalf("look 1's task is still pending as %+v", p)
		}
		if h.armed(TimerTurn) {
			t.Fatal("the wait for the retired prompt's turn is still armed, which holds every later send")
		}
		if outstanding := h.outstanding(); len(outstanding) != 0 {
			t.Fatalf("prompts still waiting on a result after the retirement = %v, want none", outstanding)
		}

		// Oh My Pi still holds the retired prompt, admitted, so it answers the next prompt busy.
		h.conn.SetStreaming(true)
		h.conn.FailPrompt(busyRefusal())
		fence.open(nextLook, next.LookID)
		h.must(next)
		h.wantPrompts(2)
		h.wantState(StateWorking)
		// Look 1's turn starts late and must not confirm look 2's task.
		h.must(StreamTurnStart{Claim: testToken})
		if p := h.pending(); p.Task != next.Task || !p.ConfirmedAt.IsZero() {
			t.Fatalf("pending in look 1's turn = %+v, want look 2's task waiting unconfirmed", p)
		}
		h.conn.FailPrompt(nil)
		h.conn.SetStreaming(false)
		h.mustQuiet(StreamTurnEnd{Claim: testToken})
		h.must(StreamPromptResult{Claim: testToken, DeliveryID: late, AgentInvoked: true})
		if sent := h.wantPrompts(3)[2]; sent.Message != next.Task || sent.DeliveryID != h.pending().ID {
			t.Fatalf("sent after look 1's turn = %+v, want look 2's task under its pending id", sent)
		}
		if p := h.pending(); p.Task != next.Task || !p.ConfirmedAt.IsZero() {
			t.Fatalf("pending after look 1's result = %+v, want look 2's task waiting for its own turn", p)
		}
	})

	t.Run("a task a busy answer holds", func(t *testing.T) {
		h, fence := readyForFirstLook(t)
		h.conn.SetStreaming(true)
		h.conn.FailPrompt(busyRefusal())
		h.must(first)
		h.wantPrompts(1)
		h.wantState(StateWorking)

		retire(h, fence)
		if p := h.claim().Pending; p != nil {
			t.Fatalf("look 1's task is still pending as %+v", p)
		}
		// The claim keeps the turn the busy answer recorded; its start and its end send nothing.
		h.wantState(StateWorking)
		h.must(StreamTurnStart{Claim: testToken})
		h.conn.FailPrompt(nil)
		h.conn.SetStreaming(false)
		h.mustQuiet(StreamTurnEnd{Claim: testToken})
		h.wantState(StateIdle)
		h.wantPrompts(1)
	})

	t.Run("a relaunch's record that still tells", func(t *testing.T) {
		h, fence := readyForFirstLook(t)
		h.must(first)
		h.must(StreamTurnStart{Claim: testToken})
		h.reportActivity("subagent")
		h.observe(runtime.Gone)
		if p := h.pending(); !p.Interrupted || !p.CheckLook.same(firstLook) {
			t.Fatalf("the relaunching claim holds %+v, want look 1's task, which the process death took back", p)
		}
		// The relaunched process says it is ready while no connection carries a prompt to it, so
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

		retire(h, fence)
		p := h.pending()
		if !relaunchTask(p.ID) || p.Task != RelaunchSentence(ended) || p.CheckLook != (CheckLook{}) {
			t.Fatalf("after the retirement the claim holds %+v, want the daemon's own delivery of the record", p)
		}
		if retired, err := h.m.RetireLookTask(h.ctx, firstLook, false); err != nil || retired {
			t.Fatalf("the row's retry = %t, %v; want the record's delivery, which names no look, left in place", retired, err)
		}

		// The connection comes back: the agent reads the record's sentence alone.
		h.connect()
		if sent := h.wantPrompts(2)[1]; sent.DeliveryID != p.ID || sent.Message != RelaunchSentence(ended) {
			t.Fatalf("the relaunched claim was sent %+v, want the record's sentence alone under %s", sent, p.ID)
		}
		h.must(StreamTurnStart{Claim: testToken})
		h.wantEndedTold(true, p.ID, "once the sentence's turn began")
		h.must(StreamTurnEnd{Claim: testToken})

		// Once told, the relaunch record is not repeated before the next look's task.
		fence.open(nextLook, next.LookID)
		h.must(next)
		if sent := h.wantPrompts(3)[2]; sent.Message != next.Task {
			t.Fatalf("prompt for the next look = %+v, want look 2's task alone", sent)
		}
	})
}
