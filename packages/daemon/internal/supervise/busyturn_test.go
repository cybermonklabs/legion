package supervise

import (
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
)

// busyTurnBegunLine is the line the agent_start of a turn recorded from the agent's word writes in
// place of a second start line (busyTurnBegun).
const busyTurnBegunLine = "supervise: the turn the agent reported has begun"

// marks reads the machine's two marks of the turn it is in, under its lock: a send's goroutine
// may be handling its outcome.
func (h *harness) marks() (busyTurn, askFirst bool) {
	h.m.mu.Lock()
	defer h.m.mu.Unlock()
	return h.m.busyTurn, h.m.askFirst
}

// busyRecorded delivers the task of run 7 to a ready worker whose agent is in a turn of its own,
// one whose start the daemon never read, and has Oh My Pi refuse the send busy.
func (h *harness) busyRecorded() {
	h.t.Helper()
	h.conn.SetStreaming(true)
	h.conn.FailPrompt(busyRefusal())
	h.must(RequestDeliver{Claim: h.token, Task: "the task", Generation: 7})
	h.wantPrompts(1)
	h.wantState(StateWorking)
}

// A worker in a turn of its own — an Envoy notice's, say, whose start the daemon never read — is
// sent its task once, and Oh My Pi answers that send busy. The answer records the claim working
// (recordBusyTurn), so nothing sends the task into that turn again: not the runtime's sweep, which
// asks the agent whether the turn is over and hears that it is still streaming (askTurnOver), not
// the shim's hello, and not the send's own acknowledgement when it lands behind its busy answer
// (fenceOutcome). The next send is the one the turn's end makes. Before, the claim stayed ready,
// and every sweep, hello and fenced acknowledgement sent the task into the busy agent again, about
// every 2.5 seconds for the length of the turn (dispatch://INFRA-3276 R4).
//
// The daemon learns of the busy answer at three places, and each is driven: the send refused
// outright (refused), and the acknowledged prompt answered busy, by a late refusal (lateRefused) or
// by its result (promptResulted), handled after the acknowledgement or before it.
func TestABusyAnswerHoldsTheTaskUntilTheTurnEnds(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// answer delivers the task to the ready worker and has Oh My Pi answer its send busy. It
		// returns the connection the task's sends went through, whose prompts are the sends.
		answer func(t *testing.T, h *harness) *fake.Conn
	}{
		{name: "the send refused busy", answer: func(t *testing.T, h *harness) *fake.Conn {
			h.busyRecorded()
			return h.conn
		}},
		{name: "the send refused busy and its result answering busy, as Oh My Pi answers one busy prompt", answer: func(t *testing.T, h *harness) *fake.Conn {
			// The pinned Oh My Pi answers a prompt that meets its own turn with three frames of
			// one id: the refusal with the busy code, an acknowledgement (which the stream drops,
			// since the refusal already answered the send), and the prompt's result with the busy
			// code (measured on v18.18.6-sami.20261118-035823). The refusal and the result are two
			// busy answers of one send: the second adds no charge, no wait and no send.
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
			// A prompt Oh My Pi acknowledged and then waited 30 seconds for an idle agent ends,
			// when another run still holds the agent, in a late refusal and a result, both with
			// the busy code (session/turn-recovery.ts at v18.18.6-sami.20261118-035823): two busy
			// answers of one send, the second adding no charge, no wait and no send.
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
			// The stream reads the busy answer while the send's goroutine is still waiting on
			// its acknowledgement: nothing orders the two.
			if err := h.m.Handle(h.ctx, StreamLateRefusal{Claim: testToken, DeliveryID: sent, Error: busyWords, Outcome: runtime.OutcomeAgentBusy}); err != nil {
				t.Fatal(err)
			}
			// The acknowledgement lands now, under an id the answer took the task back from, and
			// is fenced out. The gate lets this send through and every later one at once, so a
			// send the fence made would be counted rather than held.
			for range 4 {
				gated.release <- struct{}{}
			}
			h.m.Wait()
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

			// The turn goes on, and every trigger that used to send the task again comes and goes.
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

			// The turn ends; its agent_end is the first frame of it the daemon reads.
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

// codelessBusy is the earlier pin's busy refusal of a send as the stream hands it on: Oh My Pi's
// busy sentence and no code, which the stream mints as an outcome it cannot tell apart
// (OutcomeUnrecognised).
func codelessBusy() mintedRefusal {
	return mintedRefusal{outcome: runtime.OutcomeUnrecognised, reason: busyWords}
}

// A pod still on the earlier worker image, until its update round, runs an Oh My Pi that answers a
// prompt during a turn of its own with its busy sentence and no code, which the stream mints as
// unrecognised (a refusal) or as a prompt that ran no turn (a result). The one rule of the three
// paths that answer comes by (agentRefusalOutcome) reads it busy from what the daemon knows beside
// the words: its own record holding the claim working — here the turn the stream saw start under
// the prompt, which confirmed the task — or, where the record holds the claim ready, the agent
// saying it is streaming when asked. Either way nothing is charged, the task goes back unconfirmed
// and unread, a ready claim is recorded working, and the turn's end sends the task again. That
// turn is the agent's own, so its end line names no delivery, though a start seen under the
// prompt named the task it was taken for (disownTurn). Where neither fact holds — the agent says
// it is in no turn, or does not answer get_state — the answer is charged as the stream minted it,
// and a result that ran no turn keeps the task's read mark.
func TestACodelessBusyAnswerIsBusyWhereTheRecordOrTheAgentSaysSo(t *testing.T) {
	t.Parallel()
	paths := []struct {
		name string
		// answer delivers the task to the ready worker and has Oh My Pi answer its prompt with the
		// code-less busy answer by this path, after a turn of the agent's own started under the
		// prompt where turnSeen. It returns the connection the task's sends go through.
		answer func(t *testing.T, h *harness, turnSeen bool) *fake.Conn
		// read is whether a charged answer leaves the task's read mark standing.
		read bool
	}{
		{name: "the send refused", answer: func(t *testing.T, h *harness, turnSeen bool) *fake.Conn {
			if !turnSeen {
				h.conn.FailPrompt(codelessBusy())
				h.must(RequestDeliver{Claim: testToken, Task: "the task", Generation: 7})
				return h.conn
			}
			// The turn starts while the send is out, so the refusal lands on a claim working.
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
			// One release for this send and one for the send the turn's end makes.
			gated.release <- struct{}{}
			gated.release <- struct{}{}
			h.m.Wait()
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
		// agent is what the agent answers get_state with.
		agent func(c *fake.Conn)
		busy  bool
	}{
		// The agent would say it is in no turn if asked, so the record alone decides this row.
		{name: "the record holds the claim working", turnSeen: true, agent: func(c *fake.Conn) { c.SetStreaming(false) }, busy: true},
		{name: "the agent says it is streaming", agent: func(c *fake.Conn) { c.SetStreaming(true) }, busy: true},
		{name: "the agent says it is in no turn", agent: func(c *fake.Conn) { c.SetStreaming(false) }},
		// The remainder until the pod's update round: an agent in a turn that cannot say so in time.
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
					h.wantBudgets(Budgets{PromptFailures: 1})
					h.wantState(StateReady)
					if read := !p.DeliveredAt.IsZero(); read != path.read {
						t.Fatalf("pending after the charged answer = %+v, read %t; want read %t", p, read, path.read)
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
				h.m.Wait()
				wantTurnLine(t, h, endedLine, h.generation(), "")
				if sent := conn.Prompts(); len(sent) != 2 || sent[1].Message != "the task" || sent[1].DeliveryID != h.pending().ID {
					t.Fatalf("sends after the turn ended = %+v, want the task sent once more, under its pending id %s", sent, h.pending().ID)
				}
				h.wantBudgets(Budgets{})
			})
		}
	}
}

// A busy answer can name the prompt of the task whose wait for its turn already ran out (noTurn)
// and took the task back: Oh My Pi answers each prompt once, and that answer can come after the
// wait has moved on. It is the same statement that the agent's session is in a prompt, so a ready
// claim is recorded working on it as on the busy answer to a prompt still waited on
// (waitedOutAnswer, recordBusyTurn): no sweep or hello sends the task into the turn the agent
// named, and the next send is the one that turn's end makes. Before, the claim stayed ready and
// the next sweep sent the task into the busy agent. The wait's own charge stands, and nothing more
// is charged. The earlier pin's busy answer, which carries no code, is read by the same rule as on
// a prompt still waited on (agentRefusalOutcome): the agent says it is streaming when asked, so
// the claim is recorded working the same way.
//
// Where the answer comes in a turn whose start was taken for that earlier prompt's, the busy
// answer says that turn is the agent's own: the confirmation its start took goes back
// (waitedOutAnswer, takeBackPending), the turn runs on and its end sends the task, and its end
// line names no delivery (disownTurn).
func TestABusyAnswerToAWaitedOutPromptHoldsTheTaskUntilTheTurnEnds(t *testing.T) {
	t.Parallel()
	// waitedOut delivers the task of run 7 to a ready worker whose agent is in a prompt, has Oh
	// My Pi acknowledge it, and lets the wait for its turn run out. It returns the prompt's id.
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
	// noSendInto drives every trigger that used to send the task again, and holds the claim to
	// the sends it had before them.
	noSendInto := func(t *testing.T, h *harness, sends int) {
		t.Helper()
		h.observe(runtime.Alive)
		h.must(StreamHello{Claim: testToken, Generation: h.generation()})
		h.observe(runtime.Alive)
		if sent := h.prompts(); len(sent) != sends {
			t.Fatalf("sends into the turn = %d (%+v), want the %d made before the busy answer", len(sent), sent, sends)
		}
		h.wantState(StateWorking)
		h.wantBudgets(Budgets{PromptFailures: 1})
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

// The control: a worker in no turn is sent its task the moment it is delivered, and the
// acknowledgement leaves the claim ready, waiting for the turn the prompt starts; no busy answer
// came, so nothing is recorded. That turn confirms the task and its end retires it, and the next
// task the idle worker is given goes at once too.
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

// A claim a busy answer recorded working may never read a frame of the turn it stands for, so the
// runtime's sweep asks the agent at each pass whether that turn is over (observe, askTurnOver).
// While the agent says it is streaming — at the pin, from a prompt's admission through its turn,
// pre-turn work included — the claim stays working and the question stays armed. Once it says it
// is in no prompt, the turn ends through turnEnded at that sweep, and the task goes. An ask the
// agent leaves unanswered says nothing, and is asked again. A prompt of the task the agent
// acknowledged and never answered goes with the turn (Machine.outstanding), so it cannot hold the
// task: the send the end makes is waited on as a prompt of its own.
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
		h.advance(testRPC) // the wait for the turn runs out, and the prompt stays outstanding
		// The sweep sends the task again; the shim answers from its record of the prompt, and
		// the agent says it is streaming, so the claim is recorded working for that prompt.
		h.conn.SetStreaming(true)
		h.observe(runtime.Alive)
		h.wantPrompts(2)
		h.wantState(StateWorking)
		if got := h.outstanding(); !slices.Equal(got, []string{first}) {
			t.Fatalf("outstanding after the shim's answer = %v, want the first prompt %s", got, first)
		}

		// The prompt's turn never comes: the agent is in no prompt at the next sweep.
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

// The record is durable (durableWrite): the daemon hears the claim working once (OnDurableState),
// as it hears a turn's start, and a daemon restarted inside the turn restores the claim working
// with the question armed (askFirst), so its first sweep asks the agent rather than prompting it.
// The agent answers that it is still streaming, which disarms the question and leaves the claim
// in the turn, and the turn's own end sends the task.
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
	h.observe(runtime.Alive) // still streaming: the claim stays working, and nothing is sent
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

// The agent_start of a turn a busy answer recorded is the start of that turn, and the first frame
// of it the daemon reads (turnStartedWhileBusy). It is decided and recorded as any start is — the
// moment it began and the turn's step — but it writes no second start line, since the record wrote
// the turn's one: one start line and one end line bracket the turn, and the start writes a line
// of its own instead. The record dated the turn from the busy answer,
// its first word of it (recordBusyTurn), and the start dates it again at its own moment. It
// answers the record's question, so the sweep stops asking, and the turn's agent_end ends it. A
// turn of the agent's own confirms nothing.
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

	// The start answered the record's question: the sweep asks nothing of the turn any more.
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

// A turn first reported by the agent can lose its end even after its start arrives. The sweep
// retries the unread phase task when the agent says it is idle.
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

		// The task's own start confirms it.
		h.must(StreamTurnStart{Claim: testToken, DeliveryID: task})
		if p := h.pending(); p.ConfirmedAt.IsZero() {
			t.Fatal("the task should be confirmed after its own start")
		}
	})

	t.Run("streaming gives no second send", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.reach(StateReady)
		h.conn.SetStreaming(true)
		h.conn.FailPrompt(busyRefusal())
		h.must(RequestDeliver{Claim: testToken, Task: "the phase task", Phase: phase.Implementing, Generation: 7, Entry: 2})
		h.wantPrompts(1)
		h.wantState(StateWorking)
		h.must(StreamTurnStart{Claim: testToken})

		// Still streaming: nothing is sent.
		h.observe(runtime.Alive)
		h.wantState(StateWorking)
		h.wantPrompts(1)

		// A later idle answer still retries — the first observation did not disarm the check.
		h.conn.SetStreaming(false)
		h.conn.FailPrompt(nil)
		h.observe(runtime.Alive)
		task := h.pending().ID
		sent := h.wantPrompts(2)
		if sent[1].DeliveryID != task {
			t.Fatalf("the second send's delivery id = %s, want the same %s", sent[1].DeliveryID, task)
		}
		h.wantState(StateIdle)
	})

	t.Run("unanswered gives no second send", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.reach(StateReady)
		h.conn.SetStreaming(true)
		h.conn.FailPrompt(busyRefusal())
		h.must(RequestDeliver{Claim: testToken, Task: "the phase task", Phase: phase.Implementing, Generation: 7, Entry: 2})
		h.wantPrompts(1)
		h.wantState(StateWorking)
		h.must(StreamTurnStart{Claim: testToken})

		// The shim does not answer get_state: nothing is sent.
		h.conn.FailGetState(errors.New("the shim did not answer get_state in time"))
		h.observe(runtime.Alive)
		h.wantState(StateWorking)
		h.wantPrompts(1)

		// A later idle answer still retries — the first observation did not disarm the check.
		h.conn.FailGetState(nil)
		h.conn.SetStreaming(false)
		h.conn.FailPrompt(nil)
		h.observe(runtime.Alive)
		task := h.pending().ID
		sent := h.wantPrompts(2)
		if sent[1].DeliveryID != task {
			t.Fatalf("the second send's delivery id = %s, want the same %s", sent[1].DeliveryID, task)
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
		// The own start arrives while the send is still in flight.
		if err := h.m.Handle(h.ctx, StreamTurnStart{Claim: testToken}); err != nil {
			t.Fatal(err)
		}
		for range 4 {
			gated.release <- struct{}{}
		}
		h.m.Wait()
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

	t.Run("task queued during an own turn while streaming", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.reach(StateReady)
		h.conn.SetStreaming(true)
		h.must(StreamTurnStart{Claim: testToken})
		h.wantState(StateWorking)

		h.must(RequestDeliver{Claim: testToken, Task: "the phase task", Phase: phase.Implementing, Generation: 7, Entry: 2})
		h.wantPrompts(0)

		// Still streaming: nothing is sent, the claim stays working.
		h.observe(runtime.Alive)
		h.wantPrompts(0)
		h.wantState(StateWorking)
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

// While the prompt of the task Oh My Pi acknowledged is still outstanding, the turn the agent is
// in when the shim answers a later send from its record of that prompt, the agent streaming, is
// that prompt's (Machine.outstanding, acked). The claim is recorded working for it, and the turn's
// agent_start, when it comes, confirms the task as a start of a ready claim would
// (turnStartedWhileBusy, beginTurn): its line names the task, and the end line names the task the
// start named. The prompt's own result settles the task, and nothing is sent after it.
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
	h.must(StreamTurnStart{Claim: testToken}) // the first prompt's turn, late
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
