package supervise

import (
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

const busyTurnBegunLine = "supervise: the turn the agent reported has begun"

func (h *harness) marks() (busyTurn, askFirst bool) {
	h.m.mu.Lock()
	defer h.m.mu.Unlock()
	return h.m.busyTurn, h.m.askFirst
}

func (h *harness) busyRecorded() {
	h.t.Helper()
	h.conn.SetStreaming(true)
	h.conn.FailPrompt(busyRefusal())
	h.must(RequestDeliver{Claim: h.token, Task: "the task", Generation: 7})
	h.wantPrompts(1)
	h.wantState(StateWorking)
}

func TestABusyAnswerHoldsTheTaskUntilTheTurnEnds(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		answer func(t *testing.T, h *harness) *fake.Conn
	}{
		{name: "the send refused busy", answer: func(t *testing.T, h *harness) *fake.Conn {
			h.busyRecorded()
			return h.conn
		}},
		{name: "the send refused busy and its result answering busy, as Oh My Pi answers one busy prompt", answer: func(t *testing.T, h *harness) *fake.Conn {
			h.busyRecorded()
			sent := h.conn.Prompts()[0].DeliveryID
			h.must(StreamPromptResult{Claim: testToken, DeliveryID: sent, Error: busyWords, Outcome: runtime.OutcomeAgentBusy})
			return h.conn
		}},
		{name: "the acknowledged prompt refused busy", answer: func(t *testing.T, h *harness) *fake.Conn {
			h.conn.SetStreaming(true)
			h.must(RequestDeliver{Claim: testToken, Task: "the task", Generation: 7})
			sent := h.wantPrompts(1)[0].DeliveryID
			h.must(StreamLateRefusal{Claim: testToken, DeliveryID: sent, Error: busyWords, Outcome: runtime.OutcomeAgentBusy})
			return h.conn
		}},
		{name: "the acknowledged prompt refused busy and its result answering busy, as Oh My Pi's idle wait ends", answer: func(t *testing.T, h *harness) *fake.Conn {
			h.conn.SetStreaming(true)
			h.must(RequestDeliver{Claim: testToken, Task: "the task", Generation: 7})
			sent := h.wantPrompts(1)[0].DeliveryID
			h.must(StreamLateRefusal{Claim: testToken, DeliveryID: sent, Error: busyWords, Outcome: runtime.OutcomeAgentBusy})
			h.must(StreamPromptResult{Claim: testToken, DeliveryID: sent, Error: busyWords, Outcome: runtime.OutcomeAgentBusy})
			return h.conn
		}},
		{name: "the acknowledged prompt's result answering busy", answer: func(t *testing.T, h *harness) *fake.Conn {
			h.conn.SetStreaming(true)
			h.must(RequestDeliver{Claim: testToken, Task: "the task", Generation: 7})
			sent := h.wantPrompts(1)[0].DeliveryID
			h.must(StreamPromptResult{Claim: testToken, DeliveryID: sent, Error: busyWords, Outcome: runtime.OutcomeAgentBusy})
			return h.conn
		}},
		{name: "the busy answer handled before its own acknowledgement", answer: func(t *testing.T, h *harness) *fake.Conn {
			gated := newGatedConn()
			gated.SetStreaming(true)
			h.conns.Register(testToken, gated)
			if err := h.m.Handle(h.ctx, RequestDeliver{Claim: testToken, Task: "the task", Generation: 7}); err != nil {
				t.Fatal(err)
			}
			sent := waitFor(t, "the send", gated.entered)
			if err := h.m.Handle(h.ctx, StreamLateRefusal{Claim: testToken, DeliveryID: sent, Error: busyWords, Outcome: runtime.OutcomeAgentBusy}); err != nil {
				t.Fatal(err)
			}
			for range 4 {
				gated.release <- struct{}{}
			}
			testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
			return gated.Conn
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.reach(StateReady)
			conn := tc.answer(t, h)

			if sent := conn.Prompts(); len(sent) != 1 || sent[0].Message != "the task" {
				t.Fatalf("sends into the turn after the busy answer = %d (%+v), want the one send of the task it answered", len(sent), sent)
			}

			h.observe(runtime.Alive)
			h.must(StreamHello{Claim: testToken, Generation: h.generation()})
			h.observe(runtime.Alive)
			if sent := conn.Prompts(); len(sent) != 1 {
				t.Fatalf("sends into the turn = %d (%+v), want only the one the busy answer refused", len(sent), sent)
			}
			h.wantState(StateWorking)
			if stored := h.store.load(testToken); stored.State != StateWorking {
				t.Fatalf("the stored claim is %s after the busy answer, want it recorded working", stored.State)
			}
			if p := h.pending(); p.Task != "the task" || !p.ConfirmedAt.IsZero() || !p.DeliveredAt.IsZero() {
				t.Fatalf("pending in the turn = %+v, want the task waiting unread", p)
			}
			h.wantBudgets(Budgets{})

			conn.FailPrompt(nil)
			conn.SetStreaming(false)
			h.mustQuiet(StreamTurnEnd{Claim: testToken})
			sent := conn.Prompts()
			if len(sent) != 2 || sent[1].Message != "the task" || sent[1].DeliveryID != h.pending().ID {
				t.Fatalf("sends after the turn ended = %+v, want the task sent once more, under its pending id %s", sent, h.pending().ID)
			}
			if starts, ends := h.logs.lines(turnStartedLine), h.logs.lines(turnEndedLine); len(starts) != 1 || len(ends) != 1 {
				t.Errorf("turn lines = %d starts (%v) and %d ends (%v), want the one turn bracketed once", len(starts), starts, len(ends), ends)
			}
		})
	}
}

func codelessBusy() mintedRefusal {
	return mintedRefusal{outcome: runtime.OutcomeUnrecognised, reason: busyWords}
}

func TestACodelessBusyAnswerIsBusyWhereTheRecordOrTheAgentSaysSo(t *testing.T) {
	t.Parallel()
	paths := []struct {
		name   string
		answer func(t *testing.T, h *harness, turnSeen bool) *fake.Conn
		read   bool
	}{
		{name: "the send refused", answer: func(t *testing.T, h *harness, turnSeen bool) *fake.Conn {
			if !turnSeen {
				h.conn.FailPrompt(codelessBusy())
				h.must(RequestDeliver{Claim: testToken, Task: "the task", Generation: 7})
				return h.conn
			}
			gated := newGatedConn()
			gated.FailPrompt(codelessBusy())
			h.conns.Register(testToken, gated)
			if err := h.m.Handle(h.ctx, RequestDeliver{Claim: testToken, Task: "the task", Generation: 7}); err != nil {
				t.Fatal(err)
			}
			waitFor(t, "the send", gated.entered)
			if err := h.m.Handle(h.ctx, StreamTurnStart{Claim: testToken}); err != nil {
				t.Fatal(err)
			}
			gated.release <- struct{}{}
			gated.release <- struct{}{}
			testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
			return gated.Conn
		}},
		{name: "the acknowledged prompt refused", answer: func(t *testing.T, h *harness, turnSeen bool) *fake.Conn {
			h.must(RequestDeliver{Claim: testToken, Task: "the task", Generation: 7})
			sent := h.wantPrompts(1)[0].DeliveryID
			if turnSeen {
				h.must(StreamTurnStart{Claim: testToken})
			}
			h.must(StreamLateRefusal{Claim: testToken, DeliveryID: sent, Error: busyWords, Outcome: runtime.OutcomeUnrecognised})
			return h.conn
		}},
		{name: "the acknowledged prompt's result running no turn", read: true, answer: func(t *testing.T, h *harness, turnSeen bool) *fake.Conn {
			h.must(RequestDeliver{Claim: testToken, Task: "the task", Generation: 7})
			sent := h.wantPrompts(1)[0].DeliveryID
			if turnSeen {
				h.must(StreamTurnStart{Claim: testToken})
			}
			h.must(StreamPromptResult{Claim: testToken, DeliveryID: sent, Error: busyWords, Outcome: runtime.OutcomeNoTurnRun})
			return h.conn
		}},
	}
	for _, row := range []struct {
		name     string
		turnSeen bool
		agent    func(c *fake.Conn)
		busy     bool
	}{
		{name: "the record holds the claim working", turnSeen: true, agent: func(c *fake.Conn) { c.SetStreaming(false) }, busy: true},
		{name: "the agent says it is streaming", agent: func(c *fake.Conn) { c.SetStreaming(true) }, busy: true},
		{name: "the agent says it is in no turn", agent: func(c *fake.Conn) { c.SetStreaming(false) }},
		{name: "the agent does not answer get_state", agent: func(c *fake.Conn) {
			c.SetStreaming(true)
			c.FailGetState(errors.New("the shim did not answer get_state in time"))
		}},
	} {
		for _, path := range paths {
			t.Run(path.name+", "+row.name, func(t *testing.T) {
				h := newHarness(t)
				h.reach(StateReady)
				row.agent(h.conn)
				conn := path.answer(t, h, row.turnSeen)

				if sent := conn.Prompts(); len(sent) != 1 || sent[0].Message != "the task" {
					t.Fatalf("sends after the answer = %d (%+v), want the one send of the task it answered", len(sent), sent)
				}
				p := h.pending()
				if !p.ConfirmedAt.IsZero() {
					t.Fatalf("pending after the answer = %+v, want it unconfirmed", p)
				}
				if !row.busy {
					h.wantBudgets(Budgets{})
					h.wantState(StateReady)
					if p.SendFailures != 1 {
						t.Fatalf("pending after the answer read as a refusal = %+v, want it counted as one failed send", p)
					}
					if read := !p.DeliveredAt.IsZero(); read != path.read {
						t.Fatalf("pending after the answer read as a refusal = %+v, read %t; want read %t", p, read, path.read)
					}
					return
				}
				h.wantBudgets(Budgets{})
				h.wantState(StateWorking)
				if stored := h.store.load(testToken); stored.State != StateWorking {
					t.Fatalf("the stored claim is %s after the busy answer, want it working", stored.State)
				}
				if !p.DeliveredAt.IsZero() {
					t.Fatalf("pending after the busy answer = %+v, want it unread", p)
				}

				conn.FailPrompt(nil)
				conn.SetStreaming(false)
				h.mustQuiet(StreamTurnEnd{Claim: testToken})
				testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
				wantTurnLine(t, h, endedLine, h.generation(), "")
				if sent := conn.Prompts(); len(sent) != 2 || sent[1].Message != "the task" || sent[1].DeliveryID != h.pending().ID {
					t.Fatalf("sends after the turn ended = %+v, want the task sent once more, under its pending id %s", sent, h.pending().ID)
				}
				h.wantBudgets(Budgets{})
			})
		}
	}
}

func TestABusyAnswerToAWaitedOutPromptHoldsTheTaskUntilTheTurnEnds(t *testing.T) {
	t.Parallel()
	waitedOut := func(t *testing.T, h *harness) string {
		t.Helper()
		h.conn.SetStreaming(true)
		h.must(RequestDeliver{Claim: testToken, Task: "the task", Generation: 7})
		first := h.wantPrompts(1)[0].DeliveryID
		h.advance(testRPC)
		if p := h.pending(); p.ID != first {
			t.Fatalf("pending after the wait ran out = %+v, want the task back under its own id %s", p, first)
		}
		h.wantState(StateReady)
		h.wantBudgets(Budgets{PromptFailures: 1})
		return first
	}
	noSendInto := func(t *testing.T, h *harness, sends int) {
		t.Helper()
		h.observe(runtime.Alive)
		h.must(StreamHello{Claim: testToken, Generation: h.generation()})
		h.observe(runtime.Alive)
		if sent := h.prompts(); len(sent) != sends {
			t.Fatalf("sends into the turn = %d (%+v), want the %d made before the busy answer", len(sent), sent, sends)
		}
		h.wantState(StateWorking)
		h.wantBudgets(Budgets{})
	}

	for _, tc := range []struct {
		name   string
		answer func(h *harness, first string)
	}{
		{name: "its result answering busy", answer: func(h *harness, first string) {
			h.must(StreamPromptResult{Claim: testToken, DeliveryID: first, Error: busyWords, Outcome: runtime.OutcomeAgentBusy})
		}},
		{name: "a late refusal answering busy", answer: func(h *harness, first string) {
			h.must(StreamLateRefusal{Claim: testToken, DeliveryID: first, Error: busyWords, Outcome: runtime.OutcomeAgentBusy})
		}},
		{name: "its result answering busy with no code, the agent streaming when asked", answer: func(h *harness, first string) {
			h.must(StreamPromptResult{Claim: testToken, DeliveryID: first, Error: busyWords, Outcome: runtime.OutcomeNoTurnRun})
		}},
		{name: "a late refusal answering busy with no code, the agent streaming when asked", answer: func(h *harness, first string) {
			h.must(StreamLateRefusal{Claim: testToken, DeliveryID: first, Error: busyWords, Outcome: runtime.OutcomeUnrecognised})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.reach(StateReady)
			first := waitedOut(t, h)

			tc.answer(h, first)
			if got := h.outstanding(); len(got) != 0 {
				t.Fatalf("outstanding after the busy answer = %v, want none: the agent answered %s", got, first)
			}
			noSendInto(t, h, 1)
			if p := h.pending(); !p.ConfirmedAt.IsZero() || !p.DeliveredAt.IsZero() {
				t.Fatalf("pending in the turn = %+v, want the task waiting unread", p)
			}

			h.conn.SetStreaming(false)
			h.mustQuiet(StreamTurnEnd{Claim: testToken})
			sent := h.prompts()
			if len(sent) != 2 || sent[1].Message != "the task" || sent[1].DeliveryID != h.pending().ID {
				t.Fatalf("sends after the turn ended = %+v, want the task sent once more, under its pending id %s", sent, h.pending().ID)
			}
		})
	}

	for _, tc := range []struct {
		name   string
		answer func(first string) Event
	}{
		{name: "its result answering busy in the turn taken for it", answer: func(first string) Event {
			return StreamPromptResult{Claim: testToken, DeliveryID: first, Error: busyWords, Outcome: runtime.OutcomeAgentBusy}
		}},
		{name: "a late refusal answering busy in the turn taken for it", answer: func(first string) Event {
			return StreamLateRefusal{Claim: testToken, DeliveryID: first, Error: busyWords, Outcome: runtime.OutcomeAgentBusy}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.reach(StateReady)
			first := waitedOut(t, h)
			h.must(StreamTurnStart{Claim: testToken})
			task := h.pending().ID
			if p := h.pending(); p.ConfirmedAt.IsZero() {
				t.Fatalf("pending in the late turn = %+v, want it confirmed for the outstanding prompt %s", p, first)
			}
			wantTurnLine(t, h, startedLine, h.generation(), task)

			h.must(tc.answer(first))
			if p := h.pending(); !p.ConfirmedAt.IsZero() {
				t.Fatalf("pending after the busy answer = %+v, want the confirmation the turn took back", p)
			}
			h.wantState(StateWorking)

			h.conn.SetStreaming(false)
			h.mustQuiet(StreamTurnEnd{Claim: testToken})
			wantTurnLine(t, h, endedLine, h.generation(), "")
			if sent := h.prompts(); len(sent) != 2 || sent[1].DeliveryID != h.pending().ID {
				t.Fatalf("sends after the turn ended = %+v, want the task sent once more, under its pending id %s", sent, h.pending().ID)
			}
		})
	}
}

func TestAWorkerInNoTurnIsSentAtOnce(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)

	h.must(RequestDeliver{Claim: testToken, Task: "the task", Generation: 7})
	if sent := h.wantPrompts(1)[0]; sent.Message != "the task" || sent.DeliveryID != h.pending().ID {
		t.Fatalf("sent %+v, want the task at once under its pending id %s", sent, h.pending().ID)
	}
	h.wantState(StateReady)
	if busy, _ := h.marks(); busy {
		t.Fatalf("marks after the acknowledgement: busy turn %v, want none", busy)
	}
	if lines := h.logs.lines("busy answer"); len(lines) != 0 {
		t.Fatalf("a busy record was made with no busy answer: %v", lines)
	}

	h.must(StreamTurnStart{Claim: testToken})
	if p := h.pending(); p.ConfirmedAt.IsZero() {
		t.Fatalf("pending in the prompt's turn = %+v, want it confirmed", p)
	}
	h.must(StreamTurnEnd{Claim: testToken})
	if c := h.claim(); c.Pending != nil || c.ServingGeneration != 7 {
		t.Fatalf("after the turn: pending %+v serving %d, want the task retired and run 7 served", c.Pending, c.ServingGeneration)
	}
	h.wantState(StateIdle)
	h.wantPrompts(1)

	h.must(RequestDeliver{Claim: testToken, Task: "the next task", Generation: 8})
	if sent := h.wantPrompts(2)[1]; sent.Message != "the next task" {
		t.Fatalf("sent %+v to the idle worker, want the next task at once", sent)
	}
}

func TestABusyRecordedClaimEndsAtTheSweepWhenTheAgentStopsStreaming(t *testing.T) {
	t.Parallel()
	t.Run("an agent still streaming stays working", func(t *testing.T) {
		h := newHarness(t)
		h.reach(StateReady)
		h.busyRecorded()

		for range 3 {
			h.observe(runtime.Alive)
		}
		h.wantState(StateWorking)
		h.wantPrompts(1)
		if ends := h.logs.lines(turnEndedLine); len(ends) != 0 {
			t.Fatalf("turn ends = %v, want none: the agent is still streaming", ends)
		}
		if busy, _ := h.marks(); !busy {
			t.Fatalf("marks after three sweeps of a streaming agent: busy turn %v, want it standing", busy)
		}
	})

	t.Run("an agent in no prompt ends the turn at the sweep", func(t *testing.T) {
		h := newHarness(t)
		h.reach(StateReady)
		h.busyRecorded()
		h.observe(runtime.Alive)
		h.wantState(StateWorking)

		h.conn.SetStreaming(false)
		h.conn.FailPrompt(nil)
		h.observe(runtime.Alive)

		if lines := h.logs.lines("the turn it reported is over"); len(lines) != 1 {
			t.Fatalf("lines of the sweep's end = %v, want one", lines)
		}
		if ends := h.logs.lines(turnEndedLine); len(ends) != 1 {
			t.Fatalf("turn ends = %v, want the one the sweep found", ends)
		}
		if c := h.claim(); c.LastTurnEnd.IsZero() {
			t.Fatal("the turn the sweep ended has no end time")
		}
		if sent := h.wantPrompts(2)[1]; sent.Message != "the task" || sent.DeliveryID != h.pending().ID {
			t.Fatalf("sent %+v at the sweep's end of the turn, want the task under its pending id %s", sent, h.pending().ID)
		}
		h.wantState(StateIdle)
		if busy, _ := h.marks(); busy {
			t.Fatalf("marks after the end: busy turn %v, want none", busy)
		}
	})

	t.Run("an ask the agent leaves unanswered is asked again", func(t *testing.T) {
		h := newHarness(t)
		h.reach(StateReady)
		h.busyRecorded()

		h.conn.FailGetState(errors.New("the shim did not answer get_state in time"))
		h.observe(runtime.Alive)
		h.wantState(StateWorking)
		h.wantPrompts(1)
		if lines := h.logs.lines("did not say whether the turn it reported is over"); len(lines) != 1 {
			t.Fatalf("lines of the unanswered ask = %v, want one", lines)
		}

		h.conn.FailGetState(nil)
		h.conn.SetStreaming(false)
		h.conn.FailPrompt(nil)
		h.observe(runtime.Alive)
		h.wantState(StateIdle)
		h.wantPrompts(2)
	})

	t.Run("an outstanding prompt of the task goes with the turn", func(t *testing.T) {
		h := newHarness(t)
		h.reach(StateReady)
		h.must(RequestDeliver{Claim: testToken, Task: "the task", Generation: 7})
		first := h.wantPrompts(1)[0].DeliveryID
		h.advance(testRPC)
		h.conn.SetStreaming(true)
		h.observe(runtime.Alive)
		h.wantPrompts(2)
		h.wantState(StateWorking)
		if got := h.outstanding(); !slices.Equal(got, []string{first}) {
			t.Fatalf("outstanding after the shim's answer = %v, want the first prompt %s", got, first)
		}

		h.conn.SetStreaming(false)
		h.observe(runtime.Alive)
		h.wantState(StateIdle)
		if lines := h.logs.lines("the turn it reported is over"); len(lines) != 1 {
			t.Fatalf("lines of the sweep's end = %v, want one", lines)
		}
		if third := h.wantPrompts(3)[2].DeliveryID; third != first {
			t.Fatalf("the send at the sweep's end went under %s, want the task's own id %s", third, first)
		}
		if !h.armed(TimerTurn) {
			t.Fatal("the send at the sweep's end arms no wait for its turn: the forgotten prompt still holds the task")
		}
		h.wantBudgets(Budgets{PromptFailures: 1})
	})
}

func TestABusyRecordedClaimIsRestoredWorkingAndAskedAgain(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	var mu sync.Mutex
	var reported []ClaimState
	h.m.OnDurableState(func(_ Claim, state ClaimState) {
		mu.Lock()
		defer mu.Unlock()
		reported = append(reported, state)
	})
	h.busyRecorded()
	mu.Lock()
	heard := slices.Clone(reported)
	mu.Unlock()
	if !slices.Equal(heard, []ClaimState{StateWorking}) {
		t.Fatalf("durable states reported = %v, want the one working the busy answer recorded", heard)
	}

	h.restart()
	h.wantState(StateWorking)
	if _, askFirst := h.marks(); !askFirst {
		t.Fatal("the restored claim has no question armed for its agent")
	}
	h.observe(runtime.Alive)
	h.wantState(StateWorking)
	h.wantPrompts(1)
	if _, askFirst := h.marks(); askFirst {
		t.Fatalf("marks after the sweep: question armed %v, want the question asked and answered streaming", askFirst)
	}

	h.conn.SetStreaming(false)
	h.conn.FailPrompt(nil)
	h.must(StreamTurnEnd{Claim: testToken})
	h.wantState(StateIdle)
	if sent := h.wantPrompts(2)[1]; sent.Message != "the task" {
		t.Fatalf("sent %+v at the turn's end, want the task", sent)
	}
}

func TestTheStartOfATurnABusyAnswerRecordedWritesNoSecondStartLine(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.busyRecorded()
	recorded := h.clock.Now()
	if step := h.store.step(testToken); !step.TurnStartedAt.Equal(recorded) {
		t.Fatalf("the step after the busy answer starts its turn at %v, want the record's %v", step.TurnStartedAt, recorded)
	}
	if start := h.claim().LastTurnStart; !start.Equal(recorded) {
		t.Fatalf("the claim's turn began at %v after the busy answer, want the record's %v", start, recorded)
	}
	h.advance(time.Minute)
	h.must(StreamTurnStart{Claim: testToken})
	started := h.clock.Now()

	if starts := h.records.of(turnStartedLine); len(starts) != 1 {
		t.Fatalf("start lines = %d, want only the one the busy answer's record wrote", len(starts))
	}
	begun := h.records.of(busyTurnBegunLine)
	if len(begun) != 1 {
		t.Fatalf("lines of the recorded turn's start = %d, want one", len(begun))
	}
	if delivery, named := begun[0].attr("delivery"); named {
		t.Errorf("the start of a turn of the agent's own names delivery %v, want none", delivery)
	}
	c := h.claim()
	if !c.LastTurnStart.Equal(started) {
		t.Errorf("the claim's turn began at %v, want the start's %v", c.LastTurnStart, started)
	}
	if p := c.Pending; p == nil || !p.ConfirmedAt.IsZero() {
		t.Errorf("pending after a start of the agent's own turn = %+v, want it waiting unconfirmed", p)
	}
	if step := h.store.step(testToken); !step.TurnStartedAt.Equal(started) {
		t.Errorf("the step after the start begins its turn at %v, want the start's %v", step.TurnStartedAt, started)
	}
	if busy, _ := h.marks(); busy {
		t.Fatalf("marks after the start: busy turn %v, want none: the daemon read this start", busy)
	}

	h.conn.SetStreaming(false)
	h.observe(runtime.Alive)
	h.wantState(StateWorking)
	if ends := h.logs.lines(turnEndedLine); len(ends) != 0 {
		t.Fatalf("turn ends after the sweep = %v, want none: the turn's own end ends it now", ends)
	}

	h.conn.FailPrompt(nil)
	h.must(StreamTurnEnd{Claim: testToken})
	if ends := h.records.of(turnEndedLine); len(ends) != 1 {
		t.Fatalf("end lines = %d, want the one turn's", len(ends))
	}
	h.wantState(StateIdle)
	h.wantPrompts(2)
}

func TestTheStartOfATurnRecordedFromTheShimsAnswerConfirmsTheOutstandingPromptsTask(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: testToken, Task: "the task", Generation: 7})
	task := h.wantPrompts(1)[0].DeliveryID
	h.advance(testRPC)
	h.conn.SetStreaming(true)
	h.observe(runtime.Alive)
	h.wantPrompts(2)
	h.wantState(StateWorking)
	h.must(StreamTurnStart{Claim: testToken})
	if p := h.pending(); p.ID != task || p.ConfirmedAt.IsZero() {
		t.Fatalf("pending after the start = %+v, want %s confirmed by the outstanding prompt's turn", p, task)
	}
	if run := h.claim().ServingRun(); run != 7 {
		t.Fatalf("during the turn the claim serves run %d, want the task's 7", run)
	}
	begun := h.records.of(busyTurnBegunLine)
	if len(begun) != 1 {
		t.Fatalf("lines of the recorded turn's start = %d, want one", len(begun))
	}
	if delivery, named := begun[0].attr("delivery"); !named || delivery.String() != task {
		t.Fatalf("the start's line names delivery %v (named %v), want the task %s it confirms", delivery, named, task)
	}
	if busy, _ := h.marks(); busy {
		t.Fatalf("marks after the start: busy turn %v, want none: it is the outstanding prompt's turn", busy)
	}
	if starts := h.records.of(turnStartedLine); len(starts) != 1 {
		t.Fatalf("start lines = %d, want only the record's", len(starts))
	}

	h.mustQuiet(StreamTurnEnd{Claim: testToken})
	ends := h.records.of(turnEndedLine)
	if len(ends) != 1 {
		t.Fatalf("end lines = %d, want one", len(ends))
	}
	if delivery, named := ends[0].attr("delivery"); !named || delivery.String() != task {
		t.Errorf("the end line names delivery %v (named %v), want the task %s its start confirmed", delivery, named, task)
	}
	h.must(StreamPromptResult{Claim: testToken, DeliveryID: task, AgentInvoked: true})
	if c := h.claim(); c.Pending != nil || c.ServingGeneration != 7 {
		t.Fatalf("after the first prompt's result: pending %+v serving %d, want the task retired and run 7 served", c.Pending, c.ServingGeneration)
	}
	h.wantPrompts(2)
	if lines := h.logs.lines("dropped a stale event"); len(lines) != 0 {
		t.Errorf("an event was dropped as stale: %v", lines)
	}
}
