package supervise

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
)

// The rows of this file are one boundary: a prompt of the claim's task and its turn around a
// compaction, which is Oh My Pi's handoff. The handoff aborts no turn, and the pinned Oh My Pi
// parks a prompt that reaches it while a handoff runs, admitting and acknowledging it only once the
// handoff ends. So whatever order the prompt's acknowledgement, its turn, its result and the
// compaction's end reach the machine in, the task is sent once and its own turn confirms it — and a
// send that ends before its prompt was written leaves the task unsent, whatever turn runs.

// unansweredPrompt is what the stream answers a prompt whose frame it wrote and whose answer did
// not come within its wait (stream's Conn.Prompt).
var unansweredPrompt = fmt.Errorf("worker-stream: prompt: %w: %w", runtime.ErrPromptUnanswered, runtime.ErrNoAnswer)

// The send of a phase task is still minting the role's identity when the compaction is taken, and
// the adoption of the working copy that follows runs out its wait: no prompt frame was written.
// The task is not sent, so it stays owed and unconfirmed (refused): an unrelated turn under the
// compaction is not taken for its own, since no prompt of it exists, and the idle release that
// follows keeps the task as it keeps any owed task. Kept as a prompt the handoff held, the task
// was confirmed by that unrelated turn and retired at the release, never having run.
func TestASendWhoseAdoptionRunsOutUnderTheHandoffStaysOwedThroughAnotherTurnAndAnIdleRelease(t *testing.T) {
	h := newHarness(t)
	minting, minted := make(chan struct{}, 1), make(chan struct{})
	h.deps.Identity = func(context.Context, claim.Role, string) (runtime.GitIdentity, error) {
		select {
		case minting <- struct{}{}:
		default:
		}
		<-minted
		return runtime.GitIdentity{Name: "legion-implementer[bot]", Email: "7+legion-implementer[bot]@users.noreply.github.com"}, nil
	}
	h.restart()
	h.reach(StateReady)
	h.rt.FailAdoptWorkingCopy(fmt.Errorf("worker-stream: adopt_working_copy: %w", runtime.ErrNoAnswer))
	if err := h.m.Handle(h.ctx, RequestDeliver{Claim: testToken, Task: "the task", Phase: phase.Implementing}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-minting:
	case <-time.After(5 * time.Second):
		t.Fatal("the send never began minting the role's identity")
	}
	release := h.conn.HoldCompact()
	compacted := make(chan error, 1)
	go func() { compacted <- h.m.Compact(h.ctx, testCompactInstructions) }()
	waitForCompacting(t, h)

	close(minted) // the adoption runs out its wait, before any prompt is written
	h.m.Wait()

	owed := h.pending()
	if !owed.ConfirmedAt.IsZero() {
		t.Fatalf("after the adoption ran out the claim holds %+v, want the task unconfirmed", owed)
	}
	h.wantPrompts(0)

	h.must(StreamTurnStart{Claim: testToken})
	h.must(StreamTurnEnd{Claim: testToken})
	if p := h.claim().Pending; p == nil || p.ID != owed.ID || !p.ConfirmedAt.IsZero() {
		t.Fatalf("after an unrelated turn the claim holds %+v, want %s owed and unconfirmed: no prompt of it was sent", p, owed.ID)
	}

	release()
	if err := <-compacted; err != nil {
		t.Fatalf("compact: %v", err)
	}
	h.m.Wait()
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

// takeCompactionWithSendInFlight starts a ready claim's send of a task, holds it at a gated
// connection, and takes the compaction with that send in flight, held at the connection too. It
// answers the gated connection, the delivery id the send carries, the release of the compaction,
// and the channel its answer comes on. fail, when it is given, is what the send answers once the
// test lets it go.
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

// sendRunsOutUnderTheHandoff lets the held send go, answering no acknowledgement within its wait:
// what the send sees when Oh My Pi parks its prompt until the handoff ends. Every later send the
// connection is given goes at once, so a second send the machine makes is counted rather than held.
func sendRunsOutUnderTheHandoff(t *testing.T, h *harness, gated *gatedConn, sent string) {
	t.Helper()
	gated.release <- struct{}{}
	go func() {
		for range gated.entered {
			gated.release <- struct{}{}
		}
	}()
	h.m.Wait()
	if p := h.pending(); p.ID != sent || !p.ConfirmedAt.IsZero() {
		t.Fatalf("after the send ran out the claim holds %+v, want %s owed and unconfirmed", p, sent)
	}
}

// The send's wait runs out while Oh My Pi holds its prompt behind the handoff, and the turn that
// prompt starts reaches the machine before the compaction's end. The prompt is still the task's
// (keepHeldPrompt), so that turn's start confirms the task: the worker calls the daemon inside
// that turn, and the entry those calls serve is the confirmed task's. Read as lost, the send left
// nothing to take the turn for the task's, and the task stayed unconfirmed through its own turn.
func TestAPromptHeldPastItsWaitByTheHandoffIsConfirmedByATurnBeforeTheCompactionsEnd(t *testing.T) {
	h := newHarness(t)
	gated, sent, release, compacted := takeCompactionWithSendInFlight(t, h, unansweredPrompt)
	sendRunsOutUnderTheHandoff(t, h, gated, sent)

	h.must(StreamTurnStart{Claim: testToken})

	if p := h.claim().Pending; p == nil || p.ID != sent || p.ConfirmedAt.IsZero() {
		t.Fatalf("after its turn started the claim holds %+v, want %s confirmed", p, sent)
	}
	h.must(StreamTurnEnd{Claim: testToken})
	release()
	if err := <-compacted; err != nil {
		t.Fatalf("compact: %v", err)
	}
	h.m.Wait()
	h.must(StreamPromptResult{Claim: testToken, DeliveryID: sent, AgentInvoked: true})

	if c := h.claim(); c.Pending != nil || c.ServingGeneration != 7 {
		t.Fatalf("after the prompt's result: pending %+v serving %d, want the task retired and run 7 served", c.Pending, c.ServingGeneration)
	}
	if prompts := gated.Prompts(); len(prompts) != 1 {
		t.Fatalf("the task was prompted %d times, %+v, want once", len(prompts), prompts)
	}
}

// The same held send, and the compaction's end reaches the machine before the prompt's turn. The
// claim given back does not prompt the task a second time: the held prompt is still the task's,
// and the wait for its turn starts at the compaction's end (compactEnded, sendPending). The turn
// that then starts confirms the task, and its result settles it. Read as lost, the send was made
// again at the compaction's end.
func TestAPromptHeldPastItsWaitByTheHandoffIsSentOnceWhenTheCompactionEndsFirst(t *testing.T) {
	h := newHarness(t)
	gated, sent, release, compacted := takeCompactionWithSendInFlight(t, h, unansweredPrompt)
	sendRunsOutUnderTheHandoff(t, h, gated, sent)

	release()
	if err := <-compacted; err != nil {
		t.Fatalf("compact: %v", err)
	}
	h.m.Wait()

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

// The same held send, and no turn starts within the bound of the compaction's end. Nothing says Oh
// My Pi ever took the prompt, so the wait running out charges it nothing, and the send goes again
// under the same id (noTurn): the shim answers a prompt it has a record of from that record,
// without a second turn.
func TestAPromptHeldPastItsWaitWhoseTurnNeverStartsGoesAgainUncharged(t *testing.T) {
	h := newHarness(t)
	gated, sent, release, compacted := takeCompactionWithSendInFlight(t, h, unansweredPrompt)
	sendRunsOutUnderTheHandoff(t, h, gated, sent)
	release()
	if err := <-compacted; err != nil {
		t.Fatalf("compact: %v", err)
	}
	h.m.Wait()
	before := h.claim().Budgets

	h.advance(2 * testRPC)
	h.m.Wait()

	if got := h.claim().Budgets; got != before {
		t.Fatalf("the claim's budgets are %+v after the held prompt's wait ran out, want %+v: it is charged nothing", got, before)
	}
	prompts := gated.Prompts()
	if len(prompts) != 2 || prompts[1].DeliveryID != sent {
		t.Fatalf("the prompts are %+v, want the task and then the task again under %s", prompts, sent)
	}
}

// The same held send, and once the compaction is over Oh My Pi takes the prompt it parked and
// refuses it. The refusal reaches the machine as an unawaited one under the held send's request id,
// on the connection that sent the prompt or replayed on a later one, and it is the agent's refusal
// of the task's prompt (answersEarlierSend, lateRefused): the held entry goes and the task is taken
// back unread at once, under a new id, not left to the wait for the held prompt's turn. A busy
// answer records the claim working, charged nothing, and the end of that turn sends the task
// again; any other refusal is charged as a refused prompt. A refusal dropped as stale would leave
// the task to the wait for the held prompt's turn, which sends it again under the refused prompt's
// id.
func TestARefusalOfThePromptTheHandoffHeldTakesTheTaskBackAtOnce(t *testing.T) {
	for _, tc := range []struct {
		name    string
		outcome runtime.Outcome
		// later is how many connections after the send's own the refusal arrives on.
		later uint64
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
				Outcome: tc.outcome, Unawaited: true, ConnSequence: gated.Sequence() + tc.later})
			h.m.Wait()

			c := h.claim()
			if c.Pending == nil || c.Pending.ID == sent || !c.Pending.DeliveredAt.IsZero() {
				t.Fatalf("after the refusal the claim holds %+v, want the task taken back unread under a new id", c.Pending)
			}
			busy := tc.outcome == runtime.OutcomeAgentBusy
			if charged := c.Budgets != before; charged == busy {
				t.Fatalf("budgets %+v after the refusal, were %+v; want a charge only for a refusal that is not busy", c.Budgets, before)
			}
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
			// The wait for the held prompt's turn is over: running it out sends nothing under the
			// refused prompt's id.
			h.advance(2 * testRPC)
			h.m.Wait()
			if prompts := gated.Prompts(); slices.ContainsFunc(prompts[1:], func(p fake.Prompt) bool { return p.DeliveryID == sent }) {
				t.Fatalf("the prompts are %+v, want none after the first under the refused prompt's id %s", prompts, sent)
			}
		})
	}
}

// The same refusal of the held send, reaching the machine before the send's outcome does. The
// outcome comes from the send's goroutine after a store write, and the refusal from the stream's
// queue, so the refusal can be first: Oh My Pi refused the prompt once the handoff ended, while the
// send's goroutine still recorded the wait it ran out. Before the outcome the send is no held prompt
// yet, so the refusal is kept for it (Machine.refusedEarly), and the outcome that keeps the send as
// the held prompt reads it as that prompt's refusal (refused, readRefusedEarly): the task goes back
// unread at once, as when the refusal comes after the outcome (the rows "after the outcome"). A
// refusal the fence dropped for coming first would leave the task to the wait for the held
// prompt's turn, which sends it again under the refused prompt's id. A refusal read while the
// machine's compaction still runs finds the claim working, so it is the agent's busy answer
// whatever its code (agentRefusalOutcome), and charged nothing, in either order. The row "marked"
// has the task's read mark name its own id, as a restart's re-send of an acknowledged task under
// that id leaves it (TestAReplayedRefusalLeavesTheReSendUnderItsIdUnanswered shows the re-send):
// the fence would admit a refusal of that id as the one naming the mark, so a refusal of the send
// in flight is kept before that check; admitted first, it was used up clearing the mark, and the
// outcome then kept the prompt as held.
func TestARefusalOfTheHeldSendThatComesBeforeItsOutcomeTakesTheTaskBackAtOnce(t *testing.T) {
	for _, tc := range []struct {
		name    string
		outcome runtime.Outcome
		// later is how many connections after the send's own the refusal arrives on.
		later uint64
		// compactionRuns has the machine end the compaction only after the outcome and the
		// refusal, rather than before both.
		compactionRuns bool
		// afterOutcome has the refusal come after the send's outcome: the order keepHeldPrompt
		// already met.
		afterOutcome bool
		// marked has the task's read mark name the task's own id when the refusal comes.
		marked bool
	}{
		{name: "busy, on the connection that sent it", outcome: runtime.OutcomeAgentBusy},
		{name: "refused, replayed on a later connection", outcome: runtime.OutcomePromptRefused, later: 1},
		{name: "refused, while the compaction runs", outcome: runtime.OutcomePromptRefused, compactionRuns: true},
		{name: "busy, marked by the task's own id", outcome: runtime.OutcomeAgentBusy, marked: true},
		{name: "busy, after the outcome", outcome: runtime.OutcomeAgentBusy, afterOutcome: true},
		{name: "refused, after the outcome, while the compaction runs", outcome: runtime.OutcomePromptRefused,
			compactionRuns: true, afterOutcome: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			gated, sent, release, compacted := takeCompactionWithSendInFlight(t, h, unansweredPrompt)
			// The send's outcome is held between its wait running out and its reaching the machine
			// (Machine.sendAsked): where the goroutine still records the wait it ran out.
			asked, outcome := make(chan struct{}), make(chan struct{})
			var once sync.Once
			h.m.sendAsked = func() { once.Do(func() { close(asked); <-outcome }) }
			endCompaction := func() {
				release()
				if err := <-compacted; err != nil {
					t.Fatalf("compact: %v", err)
				}
			}
			// The refusal goes straight to the machine: the harness's own post waits for every
			// goroutine of the machine, the held send's among them.
			refuse := func() {
				if err := h.m.Handle(h.ctx, StreamLateRefusal{Claim: testToken, DeliveryID: sent, SendID: gated.lastSend().ID,
					Error: "refused", Outcome: tc.outcome, Unawaited: true, ConnSequence: gated.Sequence() + tc.later}); err != nil {
					t.Fatalf("the refusal: %v", err)
				}
			}
			before := h.claim().Budgets
			// The send's wait runs out under the handoff; every later send goes at once.
			gated.release <- struct{}{}
			go func() {
				for range gated.entered {
					gated.release <- struct{}{}
				}
			}()
			select {
			case <-asked:
			case <-time.After(helperWait(t)):
				t.Fatal("the send's wait never ran out")
			}
			if !tc.compactionRuns {
				endCompaction()
			}
			if !tc.afterOutcome {
				if tc.marked {
					h.m.mu.Lock()
					h.m.claim.Pending.MarkedBy = sent
					h.m.mu.Unlock()
				}
				refuse()
				if c := h.claim(); c.Pending == nil || c.Pending.ID != sent {
					t.Fatalf("with the send's outcome still to come the refusal left the claim holding %+v, want %s pending", c.Pending, sent)
				}
			}
			// The outcome keeps the send as the task's held prompt.
			close(outcome)
			h.m.Wait()
			if tc.afterOutcome {
				refuse()
				h.m.Wait()
			}
			if tc.compactionRuns {
				endCompaction()
				h.m.Wait()
			}

			c := h.claim()
			if c.Pending == nil || c.Pending.ID == sent || !c.Pending.DeliveredAt.IsZero() {
				t.Fatalf("after the refusal and the outcome the claim holds %+v, want the task taken back unread under a new id", c.Pending)
			}
			if _, held := h.m.heldPrompt(); held {
				t.Fatalf("after the refusal and the outcome the held prompt still stands; want it answered by its refusal")
			}
			busy := tc.outcome == runtime.OutcomeAgentBusy || tc.compactionRuns
			if charged := c.Budgets != before; charged == busy {
				t.Fatalf("budgets %+v after the refusal, were %+v; want a charge only for a refusal that is not busy", c.Budgets, before)
			}
			if busy && !tc.compactionRuns {
				if got := h.state(); got != StateWorking {
					t.Fatalf("the claim is %s after the busy refusal, want working for the turn the agent is in", got)
				}
				h.must(StreamTurnEnd{Claim: testToken})
				h.m.Wait()
				if prompts := gated.Prompts(); len(prompts) != 2 || prompts[1].DeliveryID != c.Pending.ID {
					t.Fatalf("the prompts are %+v, want the task and, at the turn's end, the task again under %s", prompts, c.Pending.ID)
				}
			}
			// No wait for the held prompt's turn is left: running it out sends nothing under the
			// refused prompt's id.
			h.advance(2 * testRPC)
			h.m.Wait()
			if prompts := gated.Prompts(); slices.ContainsFunc(prompts[1:], func(p fake.Prompt) bool { return p.DeliveryID == sent }) {
				t.Fatalf("the prompts are %+v, want none after the first under the refused prompt's id %s", prompts, sent)
			}
		})
	}
}

// The same held send of delivery D, and a refusal of an earlier send of D reaches the machine after
// the send was held: Oh My Pi refused that earlier send, the shim forgot D (shimwire.Dedupe), and
// the held send went to Oh My Pi as a prompt of its own, which it admitted once the handoff ended,
// so its turn can still start. The refusal names D but carries the earlier send's request id, so it
// says nothing of the held prompt (answersEarlierSend): the task keeps its id and its held prompt,
// nothing is charged or sent, and the held send's own refusal, when it comes, still takes the task
// back. Matched by D alone, the earlier send's refusal took the task back and sent it again while
// the held prompt could still run.
func TestARefusalOfAnEarlierSendOfTheHeldDeliveryLeavesTheHeldPrompt(t *testing.T) {
	for _, tc := range []struct {
		name    string
		outcome runtime.Outcome
		// later is how many connections after the held send's own the refusal arrives on.
		later uint64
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
				Outcome: tc.outcome, Unawaited: true, ConnSequence: gated.Sequence() + tc.later})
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
				Outcome: tc.outcome, Unawaited: true, ConnSequence: gated.Sequence() + tc.later})
			h.m.Wait()
			if c := h.claim(); c.Pending == nil || c.Pending.ID == sent {
				t.Fatalf("after the held send's own refusal the claim holds %+v, want the task taken back under a new id", c.Pending)
			}
		})
	}
}

// heldPhasePrompt holds a phase task's send past its wait under the handoff and lets the
// compaction end, so the task's prompt is held and the wait for its turn is armed. It answers the
// harness, the gated connection, the delivery id the send carried, and whether another claim of
// the issue is in a turn (Deps.IssueInTurn), false until the test sets it.
func heldPhasePrompt(t *testing.T) (*harness, *gatedConn, string, *bool) {
	t.Helper()
	h := newHarness(t)
	h.deps.Identity = func(context.Context, claim.Role, string) (runtime.GitIdentity, error) {
		return runtime.GitIdentity{Name: "legion-implementer[bot]", Email: "7+legion-implementer[bot]@users.noreply.github.com"}, nil
	}
	otherInTurn := new(bool)
	h.deps.IssueInTurn = func(string, claim.Token) (claim.Token, bool) { return testerToken, *otherInTurn }
	h.restart()
	gated, sent, release, compacted := takeCompactionWithDelivery(t, h,
		RequestDeliver{Claim: testToken, Task: "implement the plan", Phase: phase.Implementing, Generation: 7},
		unansweredPrompt)
	sendRunsOutUnderTheHandoff(t, h, gated, sent)
	release()
	if err := <-compacted; err != nil {
		t.Fatalf("compact: %v", err)
	}
	h.m.Wait()
	h.wantCalls("AdoptWorkingCopy", 1)
	return h, gated, sent, otherInTurn
}

// A phase task's held prompt reached Oh My Pi, which is in its pre-turn work (streaming) when the
// wait for its turn runs out, while another claim of the issue is in a turn. noTurn asks the agent
// before any adoption hold, so the claim is recorded working for that prompt's turn with the
// prompt still outstanding, nothing is adopted or prompted again, and the onTurnTimer row allows
// StateWorking. The prompt's own agent_start confirms the task and its result settles it.
func TestAHeldPhasePromptWhoseAgentIsStreamingAtNoTurnKeepsItsTurnAndConfirms(t *testing.T) {
	h, gated, sent, otherInTurn := heldPhasePrompt(t)

	*otherInTurn = true
	gated.SetStreaming(true)
	h.advance(2 * testRPC)

	if lines := h.logs.lines("supervise: timer"); len(lines) != 0 {
		t.Fatalf("timer errors = %v, want none: onTurnTimer allows StateWorking", lines)
	}
	if lines := h.logs.lines(errOutsideRow.Error()); len(lines) != 0 {
		t.Fatalf("outside-row errors = %v, want none", lines)
	}
	h.wantState(StateWorking)
	h.wantCalls("AdoptWorkingCopy", 1)
	if prompts := gated.Prompts(); len(prompts) != 1 {
		t.Fatalf("prompts after streaming noTurn = %+v, want only the first send", prompts)
	}
	if lines := h.logs.lines("for an earlier prompt of this phase task"); len(lines) != 1 {
		t.Fatalf("earlier-prompt turn lines = %v, want one", lines)
	}
	if lines := h.logs.lines("a claim of this issue is in a turn"); len(lines) != 0 {
		t.Fatalf("hold lines = %v, want none: the agent is asked before any adoption hold", lines)
	}
	if got := h.outstanding(); !slices.Equal(got, []string{sent}) {
		t.Fatalf("outstanding after noTurn = %v, want held prompt %s kept", got, sent)
	}

	h.must(StreamTurnStart{Claim: testToken})
	if p := h.claim().Pending; p == nil || p.ID != sent || p.ConfirmedAt.IsZero() {
		t.Fatalf("after its turn started the claim holds %+v, want %s confirmed", p, sent)
	}
	if run := h.claim().ServingRun(); run != 7 {
		t.Fatalf("during the turn the claim serves run %d, want 7", run)
	}
	begun := h.records.of(busyTurnBegunLine)
	if len(begun) != 1 {
		t.Fatalf("agent-reported turn start lines = %d, want one", len(begun))
	}
	if delivery, named := begun[0].attr("delivery"); !named || delivery.String() != sent {
		t.Fatalf("begun line delivery = %v (named %v), want %s", delivery, named, sent)
	}

	gated.SetStreaming(false)
	h.mustQuiet(StreamTurnEnd{Claim: testToken})
	h.must(StreamPromptResult{Claim: testToken, DeliveryID: sent, AgentInvoked: true})
	if c := h.claim(); c.Pending != nil || c.ServingGeneration != 7 {
		t.Fatalf("after the prompt's result: pending %+v serving %d, want the task retired and run 7 served", c.Pending, c.ServingGeneration)
	}
	h.wantCalls("AdoptWorkingCopy", 1)
	if prompts := gated.Prompts(); len(prompts) != 1 {
		t.Fatalf("the task was prompted %d times, %+v, want once", len(prompts), prompts)
	}
}

// A phase task's held prompt never reached Oh My Pi: the agent is in no turn when the wait for
// its turn runs out, and another claim of the issue is in one, so the retry is held (noTurn,
// adoptionHeld). A turn of the agent's own that starts during the hold, as an Envoy message
// starts one, confirms nothing. When the hold ends the task goes again under its id, charged
// nothing, and its own turn confirms it. Kept outstanding through the hold, the held prompt made
// that unrelated turn the task's: the task was confirmed, its retry refused as confirmed, and no
// result for it ever came.
func TestAnUnrelatedTurnWhileAHeldPhasePromptsRetryIsHeldConfirmsNothing(t *testing.T) {
	h, gated, sent, otherInTurn := heldPhasePrompt(t)
	before := h.claim().Budgets

	*otherInTurn = true
	h.advance(2 * testRPC)
	h.wantState(StateReady)
	if got := h.claim().Budgets; got != before {
		t.Fatalf("budgets after the held prompt's wait ran out = %+v, want %+v: charged nothing", got, before)
	}

	h.must(StreamTurnStart{Claim: testToken})
	if p := h.claim().Pending; p == nil || p.ID != sent || !p.ConfirmedAt.IsZero() {
		t.Fatalf("after an unrelated turn started during the hold the claim holds %+v, want %s unconfirmed", p, sent)
	}
	if got := h.outstanding(); len(got) != 0 {
		t.Fatalf("outstanding during the hold = %v, want none: the held prompt never arrived", got)
	}
	h.mustQuiet(StreamTurnEnd{Claim: testToken})
	h.wantCalls("AdoptWorkingCopy", 1)
	if prompts := gated.Prompts(); len(prompts) != 1 {
		t.Fatalf("prompts while another claim is in a turn = %+v, want only the first send", prompts)
	}

	gated.FailPrompt(nil)
	*otherInTurn = false
	h.must(IssueTurnEnded{Claim: testToken})
	prompts := gated.Prompts()
	if len(prompts) != 2 || prompts[1].DeliveryID != sent {
		t.Fatalf("prompts = %+v, want the task again under %s", prompts, sent)
	}
	h.wantCalls("AdoptWorkingCopy", 2)
	if got := h.claim().Budgets; got != before {
		t.Fatalf("budgets after the retry = %+v, want %+v: charged nothing", got, before)
	}
	h.must(StreamTurnStart{Claim: testToken})
	if p := h.claim().Pending; p == nil || p.ID != sent || p.ConfirmedAt.IsZero() {
		t.Fatalf("after its own turn started the claim holds %+v, want %s confirmed", p, sent)
	}
	h.mustQuiet(StreamTurnEnd{Claim: testToken})
	h.must(StreamPromptResult{Claim: testToken, DeliveryID: sent, AgentInvoked: true})
	if c := h.claim(); c.Pending != nil || c.ServingGeneration != 7 {
		t.Fatalf("after the prompt's result: pending %+v serving %d, want the task retired and run 7 served", c.Pending, c.ServingGeneration)
	}
}

// The ladder has just sent the owed task and Oh My Pi has accepted the prompt — acknowledged,
// with the wait for its turn armed — when the compaction is taken. The compaction is a handoff,
// which aborts no turn (dispatch://INFRA-5798 R1): the turn of a prompt Oh My Pi has admitted is
// the task's whatever the handoff does, so its start confirms the task. Its result settles the task, and
// nothing sends it again: taken back and sent again, as the daemon did around Oh My Pi's
// `compact`, which aborted that turn, the task would reach the agent twice.
func TestACompactionTakenWhileTheOwedPromptIsInFlightLeavesTheTaskToThatPromptsTurn(t *testing.T) {
	notices := 0
	h := ladderStuck(t, &notices)
	h.advance(promptRetryMax) // the ladder's next step sends the owed task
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
	// The worker calls the daemon inside this turn, so its start confirms the task: the entry
	// those calls serve is the confirmed task's (Claim.ServingEntry).
	if owed := h.claim().Pending; owed == nil || owed.ID != sent || owed.ConfirmedAt.IsZero() {
		t.Fatalf("the claim holds %+v after its accepted prompt's turn started under the compaction, want %s confirmed", owed, sent)
	}
	h.mustQuiet(StreamTurnEnd{Claim: h.token})
	h.must(StreamPromptResult{Claim: h.token, DeliveryID: sent, AgentInvoked: true})

	release()
	if err := <-compacted; err != nil {
		t.Fatalf("compact: %v", err)
	}
	h.m.Wait()
	if owed := h.claim().Pending; owed != nil {
		t.Fatalf("the claim still owes %+v after the turn of the task's accepted prompt settled it", owed)
	}
	if got := h.state(); got != StateIdle {
		t.Fatalf("the claim is %s, want it idle once the compaction and the turn are over", got)
	}
	h.wantPrompts(ladderSends + 1)
}

// The same accepted prompt, and Oh My Pi refuses the handoff at once, as the pinned build refuses
// one asked for while a turn runs, a turn counting as running from the prompt's admission. The
// compaction's end gives the claim back with the prompt's turn still to start, and sends nothing:
// the task was sent, and the wait for its turn holds the send (compactEnded, sendPending). The
// turn that follows is the task's, and its result settles it.
func TestACompactionRefusedWhileTheOwedPromptIsAcceptedSendsTheTaskNoSecondTime(t *testing.T) {
	notices := 0
	h := ladderStuck(t, &notices)
	h.advance(promptRetryMax) // the ladder's next step sends the owed task
	sent := h.wantPrompts(ladderSends + 1)[ladderSends].DeliveryID
	const inATurn = "Cannot hand off while a response is in progress"
	h.conn.RefuseCompact(inATurn)

	err := h.m.Compact(h.ctx, testCompactInstructions)

	if reason := runtimeRefusalReason(err); reason != inATurn {
		t.Fatalf("compact answered %v, want Oh My Pi's own refusal", err)
	}
	h.m.Wait()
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

// The wait for the accepted prompt's turn runs out while Oh My Pi writes the handoff, and a
// working claim ignores it. The handoff's end arms it again, from the moment the turn can start:
// Oh My Pi starts no turn while it writes the handoff document, so the turn has not been late, and the
// claim given back does not prompt the task a second time (compactEnded).
func TestTheWaitForTheAcceptedPromptsTurnStartsAgainWhenTheCompactionEnds(t *testing.T) {
	notices := 0
	h := ladderStuck(t, &notices)
	h.advance(promptRetryMax) // the ladder's next step sends the owed task
	sent := h.wantPrompts(ladderSends + 1)[ladderSends].DeliveryID
	release := h.conn.HoldCompact()
	compacted := make(chan error, 1)
	go func() { compacted <- h.m.Compact(h.ctx, testCompactInstructions) }()
	waitForCompacting(t, h)

	h.advance(2 * testRPC) // the wait armed at the acknowledgement runs out under the compaction

	release()
	if err := <-compacted; err != nil {
		t.Fatalf("compact: %v", err)
	}
	h.m.Wait()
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

// The send of a task is still on its way to Oh My Pi when the compaction is taken, and Oh My Pi's
// acknowledgement lands while the handoff runs. No turn came first for it, so it is the prompt
// taken as any other is: the task is marked read and waits for its turn (ackedInTurn, acked).
// The compaction's end gives the claim back with that turn still to start and sends the task no
// second time; the turn that follows is the task's, and its result settles it.
func TestAnAcknowledgementThatLandsUnderTheCompactionIsTheTaskSent(t *testing.T) {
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
	h.m.Wait()

	if p := h.pending(); p.ID != sent || p.DeliveredAt.IsZero() || !p.ConfirmedAt.IsZero() {
		t.Fatalf("the claim holds %+v after the acknowledgement under the compaction, want %s read and unconfirmed", p, sent)
	}
	release()
	if err := <-compacted; err != nil {
		t.Fatalf("compact: %v", err)
	}
	h.m.Wait()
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

// The accepted prompt's turn starts and ends while Oh My Pi still writes the handoff, and its
// result comes only after the compaction's end. The start confirmed the task, so the compaction's
// end arms no wait for a turn that has already run, and nothing is charged for a turn that did
// not start: the result, when it comes, settles the task.
func TestATurnThatRanUnderTheCompactionIsChargedNothingWhileItsResultIsLate(t *testing.T) {
	notices := 0
	h := ladderStuck(t, &notices)
	h.advance(promptRetryMax) // the ladder's next step sends the owed task
	sent := h.wantPrompts(ladderSends + 1)[ladderSends].DeliveryID
	before := h.claim().Budgets
	release := h.conn.HoldCompact()
	compacted := make(chan error, 1)
	go func() { compacted <- h.m.Compact(h.ctx, testCompactInstructions) }()
	waitForCompacting(t, h)

	h.must(StreamTurnStart{Claim: h.token})
	h.mustQuiet(StreamTurnEnd{Claim: h.token})
	release()
	if err := <-compacted; err != nil {
		t.Fatalf("compact: %v", err)
	}
	h.m.Wait()
	h.advance(2 * testRPC) // past the wait a turn that never started would be charged at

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

// A prompt's whole turn and result can reach the machine before the send's own acknowledgement
// while a compaction keeps the claim working. promptResulted marks the send answered, so
// fenceOutcome drops that late acknowledgement before acked and takeAck read it. The compaction's
// end then retires the task: no task stays owed, the claim is idle, and no second prompt goes out.
func TestAnAcknowledgementAfterItsPromptsResultUnderTheCompactionIsDropped(t *testing.T) {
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
	h.m.Wait()
	release()
	if err := <-compacted; err != nil {
		t.Fatalf("compact: %v", err)
	}
	h.m.Wait()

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

// The send of a task is still adopting the working copy when the compaction is taken, and an
// Envoy turn starts and ends while Oh My Pi writes the handoff. That turn is taken for the task's,
// since the task's send is in flight (turnAnswers), so it confirms the task; but only the send's
// outcome says whether the prompt went out at all, so neither the turn's end nor the
// compaction's end retires it (settle). The send then fails, and its refusal takes the
// confirmation back: the task is owed again rather than retired unsent.
func TestAForeignTurnUnderTheCompactionRetiresNothingWhileTheSendIsInFlight(t *testing.T) {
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
	if err := <-compacted; err != nil {
		t.Fatalf("compact: %v", err)
	}
	if p := h.claim().Pending; p == nil || p.ID != sent {
		t.Fatalf("the claim holds %+v after the foreign turn and the compaction ended, want %s kept while its send is in flight", p, sent)
	}

	gated.release <- struct{}{}
	h.m.Wait()

	if p := h.pending(); p.ID != sent || !p.ConfirmedAt.IsZero() {
		t.Fatalf("pending %+v after the send failed, want %s unconfirmed and owed", p, sent)
	}
}
