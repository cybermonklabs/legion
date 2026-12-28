package supervise

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

var unansweredPrompt = fmt.Errorf("worker-stream: prompt: %w: %w", runtime.ErrPromptUnanswered, runtime.ErrNoAnswer)

type lostBeforeItsWrite struct {
	runtime.Conn
	err error
}

func (c lostBeforeItsWrite) Prompt(context.Context, runtime.Send, string) error { return c.err }

func TestASendLostBeforeItsWriteUnderTheHandoffStaysOwedThroughAnotherTurnAndAnIdleRelease(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	gate := &firstPromptGate{Conn: lostBeforeItsWrite{Conn: h.conn, err: fmt.Errorf("worker-stream: prompt: %w", runtime.ErrNoAnswer)},
		entered: make(chan string, 1), answer: make(chan error, 1), done: h.ctx.Done()}
	h.conns.Register(testToken, gate)
	if err := h.m.Handle(h.ctx, RequestDeliver{Claim: testToken, Task: "the task", Phase: phase.Implementing}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the send", gate.entered)
	release := h.conn.HoldCompact()
	compacted := make(chan error, 1)
	go func() { compacted <- h.m.Compact(h.ctx, testCompactInstructions) }()
	waitForCompacting(t, h)

	gate.answer <- nil
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)

	owed := h.pending()
	if !owed.ConfirmedAt.IsZero() {
		t.Fatalf("after the send's wait ran out the claim holds %+v, want the task unconfirmed", owed)
	}
	h.wantPrompts(0)

	h.must(StreamTurnStart{Claim: testToken})
	h.must(StreamTurnEnd{Claim: testToken})
	if p := h.claim().Pending; p == nil || p.ID != owed.ID || !p.ConfirmedAt.IsZero() {
		t.Fatalf("after an unrelated turn the claim holds %+v, want %s owed and unconfirmed: no prompt of it was sent", p, owed.ID)
	}

	release()
	if err := testwait.Receive(t, "the compaction's answer", compacted); err != nil {
		t.Fatalf("compact: %v", err)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	h.must(RequestSuspend{Claim: testToken, By: SuspendedByReleased})
	h.wantState(StateSuspended)

	if p := h.claim().Pending; p == nil || p.Task != "the task" || !p.ConfirmedAt.IsZero() {
		t.Fatalf("after the idle release the claim holds %+v, want the task still owed and unconfirmed", p)
	}
	if stored := h.store.load(h.token).Pending; stored == nil || stored.Task != "the task" || !stored.ConfirmedAt.IsZero() {
		t.Fatalf("after the idle release the store holds %+v, want the task still owed and unconfirmed", stored)
	}
	h.wantPrompts(0)
}

func takeCompactionWithSendInFlight(t *testing.T, h *harness, fail error) (*gatedConn, string, func(), chan error) {
	t.Helper()
	return takeCompactionWithDelivery(t, h, RequestDeliver{Claim: testToken, Task: "the task", Generation: 7}, fail)
}

func takeCompactionWithDelivery(t *testing.T, h *harness, req RequestDeliver, fail error) (*gatedConn, string, func(), chan error) {
	t.Helper()
	h.reach(StateReady)
	gated := newGatedConn()
	if fail != nil {
		gated.FailPrompt(fail)
	}
	h.conns.Register(testToken, gated)
	if err := h.m.Handle(h.ctx, req); err != nil {
		t.Fatal(err)
	}
	sent := waitFor(t, "the send", gated.entered)
	release := gated.HoldCompact()
	compacted := make(chan error, 1)
	go func() { compacted <- h.m.Compact(h.ctx, testCompactInstructions) }()
	deadline := time.Now().Add(5 * time.Second)
	for c := h.m.View().Claim; !c.Compacting || gated.CompactsHeld() == 0; c = h.m.View().Claim {
		if time.Now().After(deadline) {
			t.Fatal("the claim never reported itself being compacted with the compaction held at its connection")
		}
		time.Sleep(time.Millisecond)
	}
	return gated, sent, release, compacted
}

func sendRunsOutUnderTheHandoff(t *testing.T, h *harness, gated *gatedConn, sent string) {
	t.Helper()
	gated.release <- struct{}{}
	releaseEverySend(t, gated)
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	if p := h.pending(); p.ID != sent || !p.ConfirmedAt.IsZero() {
		t.Fatalf("after the send ran out the claim holds %+v, want %s owed and unconfirmed", p, sent)
	}
}

func releaseEverySend(t *testing.T, gated *gatedConn) {
	t.Helper()
	stop, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		for {
			select {
			case <-gated.entered:
			case <-stop:
				return
			}
			select {
			case gated.release <- struct{}{}:
			case <-stop:
				return
			}
		}
	}()
	t.Cleanup(func() {
		close(stop)
		<-stopped
	})
}

func TestAPromptHeldPastItsWaitByTheHandoffIsConfirmedByATurnBeforeTheCompactionsEnd(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	gated, sent, release, compacted := takeCompactionWithSendInFlight(t, h, unansweredPrompt)
	sendRunsOutUnderTheHandoff(t, h, gated, sent)

	h.must(StreamTurnStart{Claim: testToken})

	if p := h.claim().Pending; p == nil || p.ID != sent || p.ConfirmedAt.IsZero() {
		t.Fatalf("after its turn started the claim holds %+v, want %s confirmed", p, sent)
	}
	h.must(StreamTurnEnd{Claim: testToken})
	release()
	if err := testwait.Receive(t, "the compaction's answer", compacted); err != nil {
		t.Fatalf("compact: %v", err)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	h.must(StreamPromptResult{Claim: testToken, DeliveryID: sent, AgentInvoked: true})

	if c := h.claim(); c.Pending != nil || c.ServingGeneration != 7 {
		t.Fatalf("after the prompt's result: pending %+v serving %d, want the task retired and run 7 served", c.Pending, c.ServingGeneration)
	}
	if prompts := gated.Prompts(); len(prompts) != 1 {
		t.Fatalf("the task was prompted %d times, %+v, want once", len(prompts), prompts)
	}
}

func TestAPromptHeldPastItsWaitByTheHandoffIsSentOnceWhenTheCompactionEndsFirst(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	gated, sent, release, compacted := takeCompactionWithSendInFlight(t, h, unansweredPrompt)
	sendRunsOutUnderTheHandoff(t, h, gated, sent)

	release()
	if err := testwait.Receive(t, "the compaction's answer", compacted); err != nil {
		t.Fatalf("compact: %v", err)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)

	if prompts := gated.Prompts(); len(prompts) != 1 {
		t.Fatalf("after the compaction's end the task was prompted %d times, %+v, want once", len(prompts), prompts)
	}
	if got := h.state(); got != StateReady {
		t.Fatalf("the claim is %s after the compaction, want the ready it was", got)
	}
	h.must(StreamTurnStart{Claim: testToken})
	if p := h.claim().Pending; p == nil || p.ID != sent || p.ConfirmedAt.IsZero() {
		t.Fatalf("after its turn started the claim holds %+v, want %s confirmed", p, sent)
	}
	h.must(StreamTurnEnd{Claim: testToken})
	h.must(StreamPromptResult{Claim: testToken, DeliveryID: sent, AgentInvoked: true})

	if c := h.claim(); c.Pending != nil || c.ServingGeneration != 7 {
		t.Fatalf("after the prompt's result: pending %+v serving %d, want the task retired and run 7 served", c.Pending, c.ServingGeneration)
	}
	if prompts := gated.Prompts(); len(prompts) != 1 {
		t.Fatalf("the task was prompted %d times, %+v, want once", len(prompts), prompts)
	}
}

func TestAPromptHeldPastItsWaitWhoseTurnNeverStartsGoesAgainUncharged(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	gated, sent, release, compacted := takeCompactionWithSendInFlight(t, h, unansweredPrompt)
	sendRunsOutUnderTheHandoff(t, h, gated, sent)
	release()
	if err := testwait.Receive(t, "the compaction's answer", compacted); err != nil {
		t.Fatalf("compact: %v", err)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	before := h.claim().Budgets

	h.advance(2 * testRPC)
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)

	if got := h.claim().Budgets; got != before {
		t.Fatalf("the claim's budgets are %+v after the held prompt's wait ran out, want %+v: it is charged nothing", got, before)
	}
	prompts := gated.Prompts()
	if len(prompts) != 2 || prompts[1].DeliveryID != sent {
		t.Fatalf("the prompts are %+v, want the task and then the task again under %s", prompts, sent)
	}
}

func TestARefusalOfThePromptTheHandoffHeldTakesTheTaskBackAtOnce(t *testing.T) {
	for _, tc := range []struct {
		name    string
		outcome runtime.Outcome
		later   uint64
	}{
		{name: "busy, on the connection that sent it", outcome: runtime.OutcomeAgentBusy},
		{name: "busy, replayed on a later connection", outcome: runtime.OutcomeAgentBusy, later: 1},
		{name: "refused, on the connection that sent it", outcome: runtime.OutcomePromptRefused},
		{name: "refused, replayed on a later connection", outcome: runtime.OutcomePromptRefused, later: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			gated, sent, release, compacted := takeCompactionWithSendInFlight(t, h, unansweredPrompt)
			sendRunsOutUnderTheHandoff(t, h, gated, sent)
			release()
			if err := <-compacted; err != nil {
				t.Fatalf("compact: %v", err)
			}
			h.m.Wait()
			before := h.claim().Budgets

			h.must(StreamLateRefusal{Claim: testToken, DeliveryID: sent, SendID: gated.lastSend().ID, Error: "refused",
				Outcome: tc.outcome, Replayed: tc.later != 0, Unanswered: tc.later == 0, ConnSequence: gated.Sequence() + tc.later})
			h.m.Wait()

			c := h.claim()
			if c.Pending == nil || c.Pending.ID != sent || !c.Pending.DeliveredAt.IsZero() {
				t.Fatalf("after the refusal the claim holds %+v, want the task taken back unread under its own id %s", c.Pending, sent)
			}
			if _, held := h.m.heldPrompt(); held {
				t.Fatalf("after the refusal the held prompt still stands; want it answered by its refusal")
			}
			busy := tc.outcome == runtime.OutcomeAgentBusy
			wantTakenBack(t, c, before, busy)
			if busy {
				if got := h.state(); got != StateWorking {
					t.Fatalf("the claim is %s after the busy refusal, want working for the turn the agent is in", got)
				}
				h.must(StreamTurnEnd{Claim: testToken})
				h.m.Wait()
				if prompts := gated.Prompts(); len(prompts) != 2 || prompts[1].DeliveryID != c.Pending.ID {
					t.Fatalf("the prompts are %+v, want the task and, at the turn's end, the task again under %s", prompts, c.Pending.ID)
				}
			}
			sends := len(gated.Prompts())
			h.advance(2 * testRPC)
			h.m.Wait()
			wantNoSecondTakeBack(t, h, gated, c, sends)
		})
	}
}

func wantTakenBack(t *testing.T, c Claim, before Budgets, busy bool) {
	t.Helper()
	want := before
	if !busy {
		want.PromptFailures++
	}
	if c.Budgets != want {
		t.Fatalf("budgets %+v after the refusal, were %+v; want %+v: one prompt failure for a refusal that is not busy, nothing for a busy one",
			c.Budgets, before, want)
	}
}

func wantNoSecondTakeBack(t *testing.T, h *harness, gated *gatedConn, takenBack Claim, sends int) {
	t.Helper()
	prompts := gated.Prompts()
	if later := prompts[sends:]; len(later) != 0 {
		t.Fatalf("the prompts made after the take-back are %+v, want none: the task was taken back a second time", later)
	}
	c := h.claim()
	if c.Pending == nil || c.Pending.ID != takenBack.Pending.ID || c.Budgets != takenBack.Budgets {
		t.Fatalf("after the held prompt's wait ran out the claim holds %+v, budgets %+v; want %s and %+v as the take-back left them",
			c.Pending, c.Budgets, takenBack.Pending.ID, takenBack.Budgets)
	}
}

func TestARefusalOfAnEarlierSendOfTheHeldDeliveryLeavesTheHeldPrompt(t *testing.T) {
	for _, tc := range []struct {
		name    string
		outcome runtime.Outcome
		later   uint64
	}{
		{name: "busy, on the connection that sent the held send", outcome: runtime.OutcomeAgentBusy},
		{name: "refused, replayed on a later connection", outcome: runtime.OutcomePromptRefused, later: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			gated, sent, release, compacted := takeCompactionWithSendInFlight(t, h, unansweredPrompt)
			sendRunsOutUnderTheHandoff(t, h, gated, sent)
			release()
			if err := <-compacted; err != nil {
				t.Fatalf("compact: %v", err)
			}
			h.m.Wait()
			before := h.claim().Budgets
			heldSend := gated.lastSend().ID
			earlier := sent + runtime.SendSeparator + "an-earlier-send"

			h.must(StreamLateRefusal{Claim: testToken, DeliveryID: sent, SendID: earlier, Error: "refused",
				Outcome: tc.outcome, Replayed: tc.later != 0, Unanswered: tc.later == 0, ConnSequence: gated.Sequence() + tc.later})
			h.m.Wait()

			c := h.claim()
			if c.Pending == nil || c.Pending.ID != sent || c.Budgets != before {
				t.Fatalf("after the earlier send's refusal the claim holds %+v, budgets %+v (were %+v); want %s kept, nothing charged",
					c.Pending, c.Budgets, before, sent)
			}
			if held, ok := h.m.heldPrompt(); !ok || held != sent {
				t.Fatalf("after the earlier send's refusal the held prompt is %q (%t), want %s still held", held, ok, sent)
			}
			if prompts := gated.Prompts(); len(prompts) != 1 {
				t.Fatalf("the prompts are %+v, want the held send alone", prompts)
			}

			h.must(StreamLateRefusal{Claim: testToken, DeliveryID: sent, SendID: heldSend, Error: "refused",
				Outcome: tc.outcome, Replayed: tc.later != 0, Unanswered: tc.later == 0, ConnSequence: gated.Sequence() + tc.later})
			h.m.Wait()
			c = h.claim()
			if c.Pending == nil || c.Pending.ID != sent || !c.Pending.DeliveredAt.IsZero() {
				t.Fatalf("after the held send's own refusal the claim holds %+v, want the task taken back unread under its own id %s", c.Pending, sent)
			}
			wantTakenBack(t, c, before, tc.outcome == runtime.OutcomeAgentBusy)
			if _, held := h.m.heldPrompt(); held {
				t.Fatalf("after the held send's own refusal the held prompt still stands; want it answered by its refusal")
			}
		})
	}
}

func TestTheHeldSendsRefusalAfterAnEarlierAcknowledgedSendTakesTheTaskBackAtOnce(t *testing.T) {
	for _, tc := range []struct {
		name    string
		outcome runtime.Outcome
		later   uint64
	}{
		{name: "refused, on the connection that sent it", outcome: runtime.OutcomePromptRefused},
		{name: "busy, replayed on a later connection", outcome: runtime.OutcomeAgentBusy, later: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			gated, sent, release, compacted := takeCompactionWithSendInFlight(t, h, unansweredPrompt)
			sendRunsOutUnderTheHandoff(t, h, gated, sent)
			release()
			if err := <-compacted; err != nil {
				t.Fatalf("compact: %v", err)
			}
			h.m.Wait()
			before := h.claim().Budgets
			heldSend := gated.lastSend().ID
			earlierAcked := sent + runtime.SendSeparator + "an-earlier-acknowledged-send"
			h.m.mu.Lock()
			h.m.prompts.read[earlierAcked] = true
			h.m.prompts.acked = earlierAcked
			h.m.mu.Unlock()

			h.must(StreamLateRefusal{Claim: testToken, DeliveryID: sent, SendID: heldSend, Error: "refused",
				Outcome: tc.outcome, Replayed: tc.later != 0, Unanswered: tc.later == 0, ConnSequence: gated.Sequence() + tc.later})
			h.m.Wait()
			c := h.claim()
			if _, held := h.m.heldPrompt(); held {
				t.Fatalf("after the held send's own refusal the held prompt still stands")
			}
			if c.Pending == nil || c.Pending.ID != sent || !c.Pending.DeliveredAt.IsZero() {
				t.Fatalf("after the held send's refusal the claim holds %+v, want the task taken back unread under its own id %s", c.Pending, sent)
			}
			wantTakenBack(t, c, before, tc.outcome == runtime.OutcomeAgentBusy)
		})
	}
}

func heldPhasePrompt(t *testing.T) (*harness, *gatedConn, string) {
	t.Helper()
	h := newHarness(t)
	gated, sent, release, compacted := takeCompactionWithDelivery(t, h,
		RequestDeliver{Claim: testToken, Task: "implement the plan", Phase: phase.Implementing, Generation: 7},
		unansweredPrompt)
	sendRunsOutUnderTheHandoff(t, h, gated, sent)
	release()
	if err := testwait.Receive(t, "the compaction's answer", compacted); err != nil {
		t.Fatalf("compact: %v", err)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	return h, gated, sent
}

func TestAHeldPhasePromptWhoseAgentIsStreamingAtNoTurnGoesAgainUnasked(t *testing.T) {
	t.Parallel()
	h, gated, sent := heldPhasePrompt(t)
	before := h.claim().Budgets

	gated.SetStreaming(true)
	gated.FailPrompt(nil)
	h.advance(testRPC)
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)

	if lines := h.logs.lines("supervise: timer"); len(lines) != 0 {
		t.Fatalf("timer errors = %v, want none", lines)
	}
	h.wantState(StateReady)
	if got := h.claim().Budgets; got != before {
		t.Fatalf("budgets after the held prompt's wait ran out = %+v, want %+v: charged nothing", got, before)
	}
	if prompts := gated.Prompts(); len(prompts) != 2 || prompts[1].DeliveryID != sent {
		t.Fatalf("prompts after noTurn = %+v, want the task again under %s", prompts, sent)
	}

	h.must(StreamTurnStart{Claim: testToken})
	if p := h.claim().Pending; p == nil || p.ID != sent || p.ConfirmedAt.IsZero() {
		t.Fatalf("after its turn started the claim holds %+v, want %s confirmed", p, sent)
	}
	gated.SetStreaming(false)
	h.mustQuiet(StreamTurnEnd{Claim: testToken})
	h.must(StreamPromptResult{Claim: testToken, DeliveryID: sent, AgentInvoked: true})
	if c := h.claim(); c.Pending != nil || c.ServingGeneration != 7 {
		t.Fatalf("after the prompt's result: pending %+v serving %d, want the task retired and run 7 served", c.Pending, c.ServingGeneration)
	}
	if prompts := gated.Prompts(); len(prompts) != 2 {
		t.Fatalf("the task was prompted %d times, %+v, want twice under one id", len(prompts), prompts)
	}
}

func TestACompactionTakenWhileTheOwedPromptIsInFlightLeavesTheTaskToThatPromptsTurn(t *testing.T) {
	t.Parallel()
	notices := 0
	h := ladderStuck(t, &notices)
	h.advance(promptRetryMax)
	sent := h.wantPrompts(ladderSends + 1)[ladderSends].DeliveryID
	if got := h.state(); got != StateIdle {
		t.Fatalf("after the ladder's send the claim is %s, want it idle waiting for the turn", got)
	}
	release := h.conn.HoldCompact()
	compacted := make(chan error, 1)
	go func() { compacted <- h.m.Compact(h.ctx, testCompactInstructions) }()
	waitForCompacting(t, h)
	if owed := h.claim().Pending; owed == nil || owed.ID != sent {
		t.Fatalf("the compaction holds the claim with %+v, want the task left under the id its accepted prompt carries, %q", owed, sent)
	}

	h.must(StreamTurnStart{Claim: h.token})
	if owed := h.claim().Pending; owed == nil || owed.ID != sent || owed.ConfirmedAt.IsZero() {
		t.Fatalf("the claim holds %+v after its accepted prompt's turn started under the compaction, want %s confirmed", owed, sent)
	}
	h.mustQuiet(StreamTurnEnd{Claim: h.token})
	h.must(StreamPromptResult{Claim: h.token, DeliveryID: sent, AgentInvoked: true})

	release()
	if err := testwait.Receive(t, "the compaction's answer", compacted); err != nil {
		t.Fatalf("compact: %v", err)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	if owed := h.claim().Pending; owed != nil {
		t.Fatalf("the claim still owes %+v after the turn of the task's accepted prompt settled it", owed)
	}
	if got := h.state(); got != StateIdle {
		t.Fatalf("the claim is %s, want it idle once the compaction and the turn are over", got)
	}
	h.wantPrompts(ladderSends + 1)
}

func TestACompactionRefusedWhileTheOwedPromptIsAcceptedSendsTheTaskNoSecondTime(t *testing.T) {
	t.Parallel()
	notices := 0
	h := ladderStuck(t, &notices)
	h.advance(promptRetryMax)
	sent := h.wantPrompts(ladderSends + 1)[ladderSends].DeliveryID
	const inATurn = "Cannot hand off while a response is in progress"
	h.conn.RefuseCompact(inATurn)

	err := h.m.Compact(h.ctx, testCompactInstructions)

	if reason := runtimeRefusalReason(err); reason != inATurn {
		t.Fatalf("compact answered %v, want Oh My Pi's own refusal", err)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	if got := h.state(); got != StateIdle {
		t.Fatalf("the claim is %s after the refused compaction, want it idle waiting for the turn", got)
	}
	h.wantPrompts(ladderSends + 1)
	if owed := h.claim().Pending; owed == nil || owed.ID != sent {
		t.Fatalf("the claim holds %+v after the refused compaction, want the task under the id its accepted prompt carries, %q", owed, sent)
	}

	h.must(StreamTurnStart{Claim: h.token})
	h.must(StreamTurnEnd{Claim: h.token})

	if owed := h.claim().Pending; owed != nil {
		t.Fatalf("the claim still owes %+v after the turn of the task's accepted prompt", owed)
	}
	h.wantPrompts(ladderSends + 1)
}

func TestTheWaitForTheAcceptedPromptsTurnStartsAgainWhenTheCompactionEnds(t *testing.T) {
	t.Parallel()
	notices := 0
	h := ladderStuck(t, &notices)
	h.advance(promptRetryMax)
	sent := h.wantPrompts(ladderSends + 1)[ladderSends].DeliveryID
	release := h.conn.HoldCompact()
	compacted := make(chan error, 1)
	go func() { compacted <- h.m.Compact(h.ctx, testCompactInstructions) }()
	waitForCompacting(t, h)

	h.advance(2 * testRPC)

	release()
	if err := testwait.Receive(t, "the compaction's answer", compacted); err != nil {
		t.Fatalf("compact: %v", err)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	h.wantPrompts(ladderSends + 1)
	if owed := h.claim().Pending; owed == nil || owed.ID != sent || !owed.ConfirmedAt.IsZero() {
		t.Fatalf("the claim holds %+v after the compaction, want the task unconfirmed under the id its accepted prompt carries, %q", owed, sent)
	}
	h.advance(testRPC / 2)
	h.wantPrompts(ladderSends + 1)

	h.must(StreamTurnStart{Claim: h.token})
	h.must(StreamTurnEnd{Claim: h.token})

	if owed := h.claim().Pending; owed != nil {
		t.Fatalf("the claim still owes %+v after the turn of the task's accepted prompt", owed)
	}
	h.wantPrompts(ladderSends + 1)
}

func TestAnAcknowledgementThatLandsUnderTheCompactionIsTheTaskSent(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	gated := newGatedConn()
	h.conns.Register(testToken, gated)
	if err := h.m.Handle(h.ctx, RequestDeliver{Claim: testToken, Task: "the task"}); err != nil {
		t.Fatal(err)
	}
	sent := waitFor(t, "the send", gated.entered)
	release := gated.HoldCompact()
	compacted := make(chan error, 1)
	go func() { compacted <- h.m.Compact(h.ctx, testCompactInstructions) }()
	deadline := time.Now().Add(5 * time.Second)
	for c := h.m.View().Claim; !c.Compacting || gated.CompactsHeld() == 0; c = h.m.View().Claim {
		if time.Now().After(deadline) {
			t.Fatal("the claim never reported itself being compacted with the compaction held at its connection")
		}
		time.Sleep(time.Millisecond)
	}

	gated.release <- struct{}{}
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)

	if p := h.pending(); p.ID != sent || p.DeliveredAt.IsZero() || !p.ConfirmedAt.IsZero() {
		t.Fatalf("the claim holds %+v after the acknowledgement under the compaction, want %s read and unconfirmed", p, sent)
	}
	release()
	if err := testwait.Receive(t, "the compaction's answer", compacted); err != nil {
		t.Fatalf("compact: %v", err)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	if got := h.state(); got != StateReady {
		t.Fatalf("the claim is %s after the compaction, want the ready it was", got)
	}
	if prompts := gated.Prompts(); len(prompts) != 1 {
		t.Fatalf("the task was prompted %d times, %+v, want once", len(prompts), prompts)
	}

	h.must(StreamTurnStart{Claim: testToken})
	h.must(StreamTurnEnd{Claim: testToken})

	if owed := h.claim().Pending; owed != nil {
		t.Fatalf("the claim still owes %+v after the turn of the task's accepted prompt", owed)
	}
	if prompts := gated.Prompts(); len(prompts) != 1 {
		t.Fatalf("the task was prompted %d times, %+v, want once", len(prompts), prompts)
	}
}

func TestATurnThatRanUnderTheCompactionIsChargedNothingWhileItsResultIsLate(t *testing.T) {
	t.Parallel()
	notices := 0
	h := ladderStuck(t, &notices)
	h.advance(promptRetryMax)
	sent := h.wantPrompts(ladderSends + 1)[ladderSends].DeliveryID
	before := h.claim().Budgets
	release := h.conn.HoldCompact()
	compacted := make(chan error, 1)
	go func() { compacted <- h.m.Compact(h.ctx, testCompactInstructions) }()
	waitForCompacting(t, h)

	h.must(StreamTurnStart{Claim: h.token})
	h.mustQuiet(StreamTurnEnd{Claim: h.token})
	release()
	if err := testwait.Receive(t, "the compaction's answer", compacted); err != nil {
		t.Fatalf("compact: %v", err)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	h.advance(2 * testRPC)

	if got := h.claim().Budgets; got != before {
		t.Fatalf("the claim's budgets are %+v after a turn that ran under the compaction, want %+v: nothing was charged", got, before)
	}
	if owed := h.claim().Pending; owed == nil || owed.ID != sent || owed.ConfirmedAt.IsZero() {
		t.Fatalf("the claim holds %+v, want %s confirmed and waiting for its prompt's result", owed, sent)
	}
	h.wantPrompts(ladderSends + 1)

	h.must(StreamPromptResult{Claim: h.token, DeliveryID: sent, AgentInvoked: true})

	if owed := h.claim().Pending; owed != nil {
		t.Fatalf("the claim still owes %+v after its prompt's result", owed)
	}
	h.wantPrompts(ladderSends + 1)
}

func TestAnAcknowledgementAfterItsPromptsResultUnderTheCompactionIsDropped(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	gated := newGatedConn()
	h.conns.Register(testToken, gated)
	if err := h.m.Handle(h.ctx, RequestDeliver{Claim: testToken, Task: "the task"}); err != nil {
		t.Fatal(err)
	}
	sent := waitFor(t, "the send", gated.entered)
	release := gated.HoldCompact()
	compacted := make(chan error, 1)
	go func() { compacted <- h.m.Compact(h.ctx, testCompactInstructions) }()
	deadline := time.Now().Add(5 * time.Second)
	for c := h.m.View().Claim; !c.Compacting || gated.CompactsHeld() == 0; c = h.m.View().Claim {
		if time.Now().After(deadline) {
			t.Fatal("the claim never reported itself being compacted with the compaction held at its connection")
		}
		time.Sleep(time.Millisecond)
	}
	for _, ev := range []Event{
		StreamTurnStart{Claim: testToken},
		StreamTurnEnd{Claim: testToken},
		StreamPromptResult{Claim: testToken, DeliveryID: sent, AgentInvoked: true},
	} {
		if err := h.m.Handle(h.ctx, ev); err != nil {
			t.Fatalf("handle %T: %v", ev, err)
		}
	}

	gated.release <- struct{}{}
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	release()
	if err := testwait.Receive(t, "the compaction's answer", compacted); err != nil {
		t.Fatalf("compact: %v", err)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)

	if owed := h.claim().Pending; owed != nil {
		t.Fatalf("the claim still owes %+v after its prompt's turn and result, and the compaction's end", owed)
	}
	if got := h.state(); got != StateIdle {
		t.Fatalf("the claim is %s, want it idle once the compaction and the turn are over", got)
	}
	if prompts := gated.Prompts(); len(prompts) != 1 {
		t.Fatalf("the task was prompted %d times, %+v, want once", len(prompts), prompts)
	}
}

func TestAForeignTurnUnderTheCompactionRetiresNothingWhileTheSendIsInFlight(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	gated := newGatedConn()
	gated.FailPrompt(errBoom)
	h.conns.Register(testToken, gated)
	if err := h.m.Handle(h.ctx, RequestDeliver{Claim: testToken, Task: "the task"}); err != nil {
		t.Fatal(err)
	}
	sent := waitFor(t, "the send", gated.entered)
	release := gated.HoldCompact()
	compacted := make(chan error, 1)
	go func() { compacted <- h.m.Compact(h.ctx, testCompactInstructions) }()
	deadline := time.Now().Add(5 * time.Second)
	for c := h.m.View().Claim; !c.Compacting || gated.CompactsHeld() == 0; c = h.m.View().Claim {
		if time.Now().After(deadline) {
			t.Fatal("the claim never reported itself being compacted with the compaction held at its connection")
		}
		time.Sleep(time.Millisecond)
	}
	for _, ev := range []Event{StreamTurnStart{Claim: testToken}, StreamTurnEnd{Claim: testToken}} {
		if err := h.m.Handle(h.ctx, ev); err != nil {
			t.Fatalf("handle %T: %v", ev, err)
		}
	}
	release()
	if err := testwait.Receive(t, "the compaction's answer", compacted); err != nil {
		t.Fatalf("compact: %v", err)
	}
	if p := h.claim().Pending; p == nil || p.ID != sent {
		t.Fatalf("the claim holds %+v after the foreign turn and the compaction ended, want %s kept while its send is in flight", p, sent)
	}

	gated.release <- struct{}{}
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)

	if p := h.pending(); p.ID != sent || !p.ConfirmedAt.IsZero() {
		t.Fatalf("pending %+v after the send failed, want %s unconfirmed and owed", p, sent)
	}
}
