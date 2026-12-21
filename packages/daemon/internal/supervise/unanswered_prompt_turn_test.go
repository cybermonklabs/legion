package supervise

import (
	"context"
	"fmt"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// unansweredFrame is how the stream reports a prompt whose frame it wrote and whose answer did not
// come within the send's wait.
var unansweredFrame = fmt.Errorf("%w: worker-stream: legion-implementer prompt: %w", runtime.ErrPromptUnanswered, context.DeadlineExceeded)

// servingEntryOne walks h's claim through entry 1's task to its turn's end, so the claim serves
// entry 1 when entry 2's task comes.
func servingEntryOne(t *testing.T, h *harness) {
	t.Helper()
	h.must(RequestDeliver{Claim: testToken, Task: "implement the plan", Phase: phase.Implementing, Generation: 7, Entry: 1})
	h.must(StreamTurnStart{Claim: testToken, DeliveryID: h.pending().ID})
	h.must(StreamTurnEnd{Claim: testToken})
	if got := h.claim().ServingEntry(""); got != 1 {
		t.Fatalf("after entry 1's turn the claim serves entry %d, want 1", got)
	}
}

// A send whose prompt frame was written and whose answer did not come within its wait reaches a
// slow agent all the same, which takes the prompt after the wait and runs its turn. The sweep's
// re-send then finds the agent in a turn the daemon has not seen start, and that turn's own start
// names no prompt. Through that turn the claim is read on the entry ServingAt answers, which is
// the entry the completion route weighs every completion of the turn against (rule 8 of the
// workflow core's report): read on the entry before the task's, the worker's completion of the
// task is refused HANDOFF_STALE_ENTRY and the worker is told to wait for a task the turn's result
// then retires.
//
// The control is a send that failed before its prompt was written: no prompt of the task can be
// running, so the turn is the agent's own and the claim stays on the entry it served.
func TestATurnTheDaemonInfersAfterAPromptWrittenWithNoAnswerIsThatTasksTurn(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		fail  error
		entry int64
	}{
		{name: "the prompt was written and no answer came", fail: unansweredFrame, entry: 2},
		{name: "the send failed before its prompt was written", fail: errBoom, entry: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := adoptingHarness(t)
			servingEntryOne(t, h)

			// Entry 2's send fails.
			h.conn.FailPrompt(tc.fail)
			h.must(RequestDeliver{Claim: testToken, Task: "implement the plan again", Phase: phase.Implementing, Generation: 7, Entry: 2})
			h.conn.FailPrompt(nil)
			task := h.pending()
			if task.Entry != 2 || !task.ConfirmedAt.IsZero() {
				t.Fatalf("after the failed send the claim holds %+v, want entry 2's task unconfirmed", task)
			}

			// The sweep's re-send finds the agent in a turn the daemon has not seen start, and that
			// turn's own start arrives, naming no prompt.
			h.conn.SetStreaming(true)
			h.observe(runtime.Alive)
			if lines := h.logs.lines(`msg="supervise: the agent is in a turn the daemon has not seen start`); len(lines) != 1 {
				t.Fatalf("logged %v, want the re-send held for one turn the daemon has not seen start", lines)
			}
			h.mustQuiet(StreamTurnStart{Claim: testToken})

			if _, entry := h.claim().ServingAt(7, phase.Implementing, ""); entry != tc.entry {
				t.Fatalf("in that turn the claim serves entry %d, want %d: it is the entry a completion of the turn is weighed against",
					entry, tc.entry)
			}
			if tc.entry != 2 {
				return
			}
			if lines := h.logs.lines(AwaitsResultLine, task.ID, "unanswered prompt"); len(lines) != 1 {
				t.Fatalf("lines of the confirmation in doubt = %v, want one naming the unanswered prompt", lines)
			}

			// The turn ends and its result comes: the task is served, and no prompt of it is sent
			// again.
			h.conn.SetStreaming(false)
			h.mustQuiet(StreamTurnEnd{Claim: testToken})
			h.mustQuiet(StreamPromptResult{Claim: testToken, DeliveryID: task.ID, AgentInvoked: true, Status: shimwire.PromptStatusCompleted})
			if c := h.claim(); c.Pending != nil || c.ServingEntry("") != 2 {
				t.Fatalf("after the turn's result the claim holds %+v and serves entry %d, want the task retired at entry 2",
					c.Pending, c.ServingEntry(""))
			}
			h.wantPrompts(2)
		})
	}
}

// The same prompt's turn can start while its send is still out, its start read before the send's
// unanswered outcome: the stream reader posts the start and the send's goroutine posts the outcome
// apart. The start takes the task for its own (turnBySend), and the outcome keeps that
// confirmation, in doubt, so the claim stays on the task's own entry through the turn.
func TestAnUnansweredSendKeepsTheConfirmationATurnTookWhileItWasOut(t *testing.T) {
	t.Parallel()
	h, gated, handle := adoptionGatedReady(t)

	// Entry 1's task, through the adoption gate, served.
	handle(RequestDeliver{Claim: testToken, Task: "implement the plan", Phase: phase.Implementing, Generation: 7, Entry: 1})
	waitFor(t, "entry 1's adoption", gated.entered)
	gated.release <- struct{}{}
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	handle(StreamTurnStart{Claim: testToken, DeliveryID: h.pending().ID})
	handle(StreamTurnEnd{Claim: testToken})
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)

	// Entry 2's send is out, its prompt written with no answer to come; the turn starts first.
	h.conn.FailPrompt(unansweredFrame)
	handle(RequestDeliver{Claim: testToken, Task: "implement the plan again", Phase: phase.Implementing, Generation: 7, Entry: 2})
	waitFor(t, "entry 2's adoption", gated.entered)
	task := h.pending()
	handle(StreamTurnStart{Claim: testToken})
	gated.release <- struct{}{}
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	h.conn.FailPrompt(nil)

	if p := h.pending(); p.ID != task.ID || p.ConfirmedAt.IsZero() {
		t.Fatalf("after the unanswered outcome the claim holds %+v, want %s still confirmed", p, task.ID)
	}
	if _, entry := h.claim().ServingAt(7, phase.Implementing, ""); entry != 2 {
		t.Fatalf("in the turn the claim serves entry %d, want 2: it is the entry a completion of the turn is weighed against", entry)
	}
	if lines := h.logs.lines(AwaitsResultLine, task.ID, "unanswered prompt"); len(lines) != 1 {
		t.Fatalf("lines of the confirmation in doubt = %v, want one naming the unanswered prompt", lines)
	}
}

// A turn taken for an unanswered prompt's may be another input's, an Envoy notice's say, with the
// prompt never run. No result of the task then comes, and once the bound of a confirmation in
// doubt passes the task goes out again, so a wrong guess costs the bound and never the task.
func TestAnUnansweredPromptsTurnThatWasNotItsOwnSendsTheTaskAgainAfterTheBound(t *testing.T) {
	t.Parallel()
	h := adoptingHarness(t)
	servingEntryOne(t, h)

	h.conn.FailPrompt(unansweredFrame)
	h.must(RequestDeliver{Claim: testToken, Task: "implement the plan again", Phase: phase.Implementing, Generation: 7, Entry: 2})
	h.conn.FailPrompt(nil)
	task := h.pending()
	sent := len(h.prompts())

	h.mustQuiet(StreamTurnStart{Claim: testToken})
	h.mustQuiet(StreamTurnEnd{Claim: testToken})
	if p := h.pending(); p.ID != task.ID || p.ConfirmedAt.IsZero() || len(h.prompts()) != sent {
		t.Fatalf("after the turn the claim holds %+v with %d prompts, want %s kept confirmed and unsent while its result may come",
			p, len(h.prompts()), task.ID)
	}

	h.advance(testRPC)
	if lines := h.logs.lines(ResentInDoubtLine, task.ID, "unanswered prompt"); len(lines) != 1 {
		t.Fatalf("lines of the task sent again = %v, want one naming the unanswered prompt", lines)
	}
	if prompts := h.prompts(); len(prompts) != sent+1 || prompts[sent].DeliveryID != task.ID {
		t.Fatalf("prompts after the bound = %+v, want the task sent once more under its id", prompts)
	}
}

// The agent's own refusal of a re-send of the task ends what an unanswered prompt stood for: the
// shim answers a second prompt of the same delivery id with Oh My Pi's answer to the first, so a
// busy or refused answer says no prompt of the task is to run. A turn that starts after it,
// naming no prompt, is the agent's own. The control is the same re-send failing before its prompt
// is written, which says nothing of the first prompt: its late turn is still the task's.
func TestTheAgentsRefusalOfAReSendEndsWhatAnUnansweredPromptStoodFor(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		resend error
		entry  int64
	}{
		{name: "the agent answers the re-send busy", resend: busyRefusal(), entry: 1},
		{name: "the agent refuses the re-send while in no turn", resend: outcomeRefusal(runtime.OutcomePromptRefused), entry: 1},
		{name: "the re-send fails before its prompt is written", resend: errBoom, entry: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := adoptingHarness(t)
			servingEntryOne(t, h)

			h.conn.FailPrompt(unansweredFrame)
			h.must(RequestDeliver{Claim: testToken, Task: "implement the plan again", Phase: phase.Implementing, Generation: 7, Entry: 2})
			task := h.pending()
			// The sweep's re-send, with the agent not streaming, so the send is made.
			h.conn.FailPrompt(tc.resend)
			h.observe(runtime.Alive)
			h.conn.FailPrompt(nil)
			if prompts := h.prompts(); len(prompts) < 3 || prompts[len(prompts)-1].DeliveryID != task.ID {
				t.Fatalf("prompts = %+v, want the sweep's re-send of %s", prompts, task.ID)
			}

			h.mustQuiet(StreamTurnStart{Claim: testToken})
			if _, entry := h.claim().ServingAt(7, phase.Implementing, ""); entry != tc.entry {
				t.Fatalf("in the turn after the re-send the claim serves entry %d, want %d", entry, tc.entry)
			}
		})
	}
}

// A turn of another input's can take the task while an unanswered send is still adopting
// (turnBySend), and the send's outcome then keeps that confirmation in doubt. The prompt's own turn
// can still come after that turn, once the bound has taken the task back, with the re-send held
// for it and its start naming no prompt: that turn is the task's, in doubt, so the claim is read
// on the task's own entry through it, its end sends nothing, and the task's result retires the
// task with no further prompt.
func TestAnUnansweredPromptsLateTurnAfterAKeptConfirmationIsTheTasks(t *testing.T) {
	t.Parallel()
	h, gated, handle := adoptionGatedReady(t)

	handle(RequestDeliver{Claim: testToken, Task: "implement the plan", Phase: phase.Implementing, Generation: 7, Entry: 1})
	waitFor(t, "entry 1's adoption", gated.entered)
	gated.release <- struct{}{}
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	handle(StreamTurnStart{Claim: testToken, DeliveryID: h.pending().ID})
	handle(StreamTurnEnd{Claim: testToken})
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)

	h.conn.FailPrompt(unansweredFrame)
	handle(RequestDeliver{Claim: testToken, Task: "implement the plan again", Phase: phase.Implementing, Generation: 7, Entry: 2})
	waitFor(t, "entry 2's adoption", gated.entered)
	task := h.pending()
	handle(StreamTurnStart{Claim: testToken})
	gated.release <- struct{}{}
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	h.conn.FailPrompt(nil)
	handle(StreamTurnEnd{Claim: testToken})
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)

	// The bound passes with the agent in a turn the daemon has not seen start, which holds the
	// task's re-send, and that turn's own start then arrives.
	h.conn.SetStreaming(true)
	h.advance(testRPC)
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	if lines := h.logs.lines(ResentInDoubtLine, task.ID); len(lines) != 1 {
		t.Fatalf("lines of the bound's take-back = %v, want one", lines)
	}
	sent := len(h.prompts())
	handle(StreamTurnStart{Claim: testToken})
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	if _, entry := h.claim().ServingAt(7, phase.Implementing, ""); entry != 2 {
		t.Fatalf("in the prompt's late turn the claim serves entry %d, want 2: it is the entry a completion of the turn is weighed against", entry)
	}
	if lines := h.logs.lines(AwaitsResultLine, task.ID, "unanswered prompt"); len(lines) != 2 {
		t.Fatalf("doubt lines naming the unanswered prompt = %v, want the kept confirmation's and the late turn's", lines)
	}

	h.conn.SetStreaming(false)
	handle(StreamTurnEnd{Claim: testToken})
	handle(StreamPromptResult{Claim: testToken, DeliveryID: task.ID, AgentInvoked: true, Status: shimwire.PromptStatusCompleted})
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	if c := h.claim(); c.Pending != nil || c.ServingEntry("") != 2 {
		t.Fatalf("after the turn's result the claim holds %+v and serves entry %d, want the task retired at entry 2",
			c.Pending, c.ServingEntry(""))
	}
	if prompts := h.prompts(); len(prompts) != sent {
		t.Fatalf("prompts after the late turn = %+v, want none past the %d before it", prompts, sent)
	}
}

// The first prompt of a task can go out unanswered, and the sweep's re-send then starts with the
// agent in no turn. The first prompt's late turn can start while the re-send is still adopting the
// working copy, so the start takes the task for the re-send's own (turnBySend). A re-send that then
// fails before its prompt is written says nothing of the first prompt, whose frame went out: the
// turn is likely that prompt's, so the confirmation stays, in doubt, and the claim is read on the
// task's own entry through the turn. Read on the entry before, the worker's completion of the task
// in that turn is refused HANDOFF_STALE_ENTRY, the failure an unanswered prompt's mark exists to
// stop.
//
// The controls take the confirmation back, so the claim stays on entry 1. In one, the agent
// answers the re-send busy: the shim answers a re-send of the same id with Oh My Pi's answer to the
// first prompt, so no prompt of the task is to run. In the other, no earlier prompt went out, and
// the task's only send fails before its prompt is written.
func TestAnUnansweredPromptsLateTurnDuringAReSendThatFailsBeforeItsWriteIsTheTasks(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		unanswered bool
		send       error
		entry      int64
	}{
		{name: "the first prompt went out unanswered and the re-send fails before its write", unanswered: true, send: errBoom, entry: 2},
		{name: "the first prompt went out unanswered and the agent answers the re-send busy", unanswered: true, send: busyRefusal(), entry: 1},
		{name: "no prompt went out and the send fails before its write", send: errBoom, entry: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h, gated, handle := adoptionGatedReady(t)

			// Entry 1's task, through the adoption gate, served.
			handle(RequestDeliver{Claim: testToken, Task: "implement the plan", Phase: phase.Implementing, Generation: 7, Entry: 1})
			waitFor(t, "entry 1's adoption", gated.entered)
			gated.release <- struct{}{}
			testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
			handle(StreamTurnStart{Claim: testToken, DeliveryID: h.pending().ID})
			handle(StreamTurnEnd{Claim: testToken})
			testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)

			if tc.unanswered {
				// Entry 2's first send writes its prompt, and no answer comes within its wait. The
				// agent is in no turn, so the sweep's re-send is made.
				h.conn.FailPrompt(unansweredFrame)
				handle(RequestDeliver{Claim: testToken, Task: "implement the plan again", Phase: phase.Implementing, Generation: 7, Entry: 2})
				waitFor(t, "entry 2's first adoption", gated.entered)
				gated.release <- struct{}{}
				testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
				if p := h.pending(); p.Entry != 2 || !p.ConfirmedAt.IsZero() {
					t.Fatalf("after the unanswered send the claim holds %+v, want entry 2's task unconfirmed", p)
				}
				h.conn.FailPrompt(tc.send)
				handle(RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Alive, At: h.clock.Now()}})
			} else {
				h.conn.FailPrompt(tc.send)
				handle(RequestDeliver{Claim: testToken, Task: "implement the plan again", Phase: phase.Implementing, Generation: 7, Entry: 2})
			}
			waitFor(t, "the send's adoption", gated.entered)
			task := h.pending()

			// The turn starts while that send still adopts, and the send then fails.
			handle(StreamTurnStart{Claim: testToken})
			gated.release <- struct{}{}
			testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
			h.conn.FailPrompt(nil)
			sent := len(h.prompts())

			if _, entry := h.claim().ServingAt(7, phase.Implementing, ""); entry != tc.entry {
				t.Fatalf("in the turn the claim serves entry %d, want %d: it is the entry a completion of the turn is weighed against", entry, tc.entry)
			}
			if tc.entry != 2 {
				return
			}
			if lines := h.logs.lines(AwaitsResultLine, task.ID, "unanswered prompt"); len(lines) != 1 {
				t.Fatalf("lines of the confirmation in doubt = %v, want one naming the unanswered prompt", lines)
			}

			// The turn ends and its result comes: the task is served at entry 2, with no prompt
			// sent past the failed re-send.
			handle(StreamTurnEnd{Claim: testToken})
			handle(StreamPromptResult{Claim: testToken, DeliveryID: task.ID, AgentInvoked: true, Status: shimwire.PromptStatusCompleted})
			testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
			if c := h.claim(); c.Pending != nil || c.ServingEntry("") != 2 {
				t.Fatalf("after the turn's result the claim holds %+v and serves entry %d, want the task retired at entry 2",
					c.Pending, c.ServingEntry(""))
			}
			if prompts := h.prompts(); len(prompts) != sent {
				t.Fatalf("prompts after the turn = %+v, want none past the %d before it", prompts, sent)
			}
		})
	}
}

// Oh My Pi can answer an unanswered prompt late, refusing it: the stream posts that as a late
// refusal marked unanswered. It says the prompt ran no turn, so the mark its send set goes: a turn
// that starts after it, naming no prompt, is the agent's own, and the claim stays on the entry it
// served. A turn already taken for the prompt, in doubt, was not the task's either: the task goes
// back unread at once, and the turn's end sends it again, with no wait for the doubt's bound. The
// control rows are the same turns with no refusal: each is taken for the task.
func TestAnUnansweredPromptsLateRefusalEndsWhatItsSendStoodFor(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		refused       bool
		refusedInTurn bool
		entry         int64
	}{
		{name: "the refusal comes before a turn starts", refused: true, entry: 1},
		{name: "the refusal comes inside the turn taken for the prompt", refusedInTurn: true, entry: 1},
		{name: "no refusal comes", entry: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := adoptingHarness(t)
			servingEntryOne(t, h)

			h.conn.FailPrompt(unansweredFrame)
			h.must(RequestDeliver{Claim: testToken, Task: "implement the plan again", Phase: phase.Implementing, Generation: 7, Entry: 2})
			h.conn.FailPrompt(nil)
			task := h.pending()
			sent := len(h.prompts())
			refusal := StreamLateRefusal{Claim: testToken, DeliveryID: task.ID, Error: "the model provider refused the request",
				Outcome: runtime.OutcomePromptRefused, Unanswered: true, Request: h.prompts()[sent-1].Request}

			if tc.refused {
				h.mustQuiet(refusal)
			}
			h.mustQuiet(StreamTurnStart{Claim: testToken})
			if tc.refusedInTurn {
				h.mustQuiet(refusal)
			}
			if _, entry := h.claim().ServingAt(7, phase.Implementing, ""); entry != tc.entry {
				t.Fatalf("in the turn the claim serves entry %d, want %d", entry, tc.entry)
			}
			if tc.entry == 2 {
				return
			}

			h.mustQuiet(StreamTurnEnd{Claim: testToken})
			if prompts := h.prompts(); len(prompts) != sent+1 || prompts[sent].DeliveryID != task.ID {
				t.Fatalf("prompts after the turn = %+v, want the task sent again under its id at the turn's end", prompts)
			}
			if lines := h.logs.lines(ResentInDoubtLine, task.ID); len(lines) != 0 {
				t.Fatalf("lines of a bound's take-back = %v, want none: the refusal settled the prompt", lines)
			}
		})
	}
}

// A late refusal of an unanswered send can reach the machine after a newer send of the task has
// had its own outcome read, since the refusal comes through the stream and the claim's inbox while
// each send posts its outcome itself: Oh My Pi refused the first prompt, the shim dropped its
// record, and the sweep's re-send reached Oh My Pi as a real prompt and went unanswered in turn.
// The refusal answers the first send's request, so the re-send's mark stands, and a turn that
// starts after it, naming no prompt, is still taken for the task. The control is the refusal of
// the re-send's own request, which ends that mark.
func TestALateRefusalOfAnEarlierUnansweredSendLeavesTheNewerSendsMark(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		refuses int
		entry   int64
	}{
		{name: "the refusal names the first send's request", refuses: 0, entry: 2},
		{name: "the refusal names the re-send's request", refuses: 1, entry: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := adoptingHarness(t)
			servingEntryOne(t, h)
			h.conn.FailPrompt(unansweredFrame)
			h.must(RequestDeliver{Claim: testToken, Task: "implement the plan again", Phase: phase.Implementing, Generation: 7, Entry: 2})
			task := h.pending()
			// The sweep's re-send, with the agent not streaming, goes unanswered too.
			h.observe(runtime.Alive)
			h.conn.FailPrompt(nil)
			prompts := h.prompts()
			if len(prompts) < 3 || prompts[len(prompts)-2].DeliveryID != task.ID || prompts[len(prompts)-1].DeliveryID != task.ID {
				t.Fatalf("prompts = %+v, want the task's first send and the sweep's re-send", prompts)
			}
			sends := prompts[len(prompts)-2:]

			h.mustQuiet(StreamLateRefusal{Claim: testToken, DeliveryID: task.ID, Error: "the model provider refused the request",
				Outcome: runtime.OutcomePromptRefused, Unanswered: true, Request: sends[tc.refuses].Request})
			h.mustQuiet(StreamTurnStart{Claim: testToken})
			if _, entry := h.claim().ServingAt(7, phase.Implementing, ""); entry != tc.entry {
				t.Fatalf("in the turn after the refusal the claim serves entry %d, want %d", entry, tc.entry)
			}
		})
	}
}

// An earlier send of the task may have been acknowledged, and then refused busy, before the send
// that went unanswered. The unanswered send's late refusal still ends its mark: it names a prompt
// that was never acknowledged, so it is no other send's refusal of the acknowledged one, and a turn
// that starts after it, naming no prompt, is the agent's own. The control row has no earlier
// acknowledgement.
func TestAnUnansweredPromptsLateRefusalEndsItsMarkAfterAnEarlierAcknowledgedSend(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		earlierAck bool
	}{
		{name: "no earlier send was acknowledged", earlierAck: false},
		{name: "an earlier send of the task was acknowledged, then refused busy", earlierAck: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := adoptingHarness(t)
			servingEntryOne(t, h)

			if tc.earlierAck {
				h.must(RequestDeliver{Claim: testToken, Task: "implement the plan again", Phase: phase.Implementing, Generation: 7, Entry: 2})
				task := h.pending()
				prompts := h.prompts()
				first := prompts[len(prompts)-1]
				if first.DeliveryID != task.ID {
					t.Fatalf("prompts = %+v, want the task's first send", prompts)
				}
				h.must(StreamLateRefusal{Claim: testToken, DeliveryID: task.ID, Error: busyWords, Outcome: runtime.OutcomeAgentBusy, Request: first.Request})
				// The busy turn's end sends the task again, and that send goes unanswered.
				h.conn.FailPrompt(unansweredFrame)
				h.mustQuiet(StreamTurnEnd{Claim: testToken})
				h.conn.FailPrompt(nil)
			} else {
				h.conn.FailPrompt(unansweredFrame)
				h.must(RequestDeliver{Claim: testToken, Task: "implement the plan again", Phase: phase.Implementing, Generation: 7, Entry: 2})
				h.conn.FailPrompt(nil)
			}
			task := h.pending()
			prompts := h.prompts()
			last := prompts[len(prompts)-1]
			if last.DeliveryID != task.ID {
				t.Fatalf("prompts = %+v, want the task's unanswered send last", prompts)
			}

			h.mustQuiet(StreamLateRefusal{Claim: testToken, DeliveryID: task.ID, Error: "the model provider refused the request",
				Outcome: runtime.OutcomePromptRefused, Unanswered: true, Request: last.Request})
			h.mustQuiet(StreamTurnStart{Claim: testToken})
			if _, entry := h.claim().ServingAt(7, phase.Implementing, ""); entry != 1 {
				t.Fatalf("in the turn after the refusal the claim serves entry %d, want 1: the refused prompt runs no turn", entry)
			}
		})
	}
}
