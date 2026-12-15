package supervise

import (
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
)

// An early refusal is an unawaited refusal of the send in flight, named by its request id, that
// reaches the machine before that send's outcome does (Machine.refusedEarly). The outcome comes
// from the send's goroutine, after its write of the send's result to the worker lane where it makes
// one, and the refusal from the stream's queue, so the refusal can be first. These tests hold the
// outcome back and hand the machine the refusal first, and the other way round, and want the same
// decision in both orders.

// holdSendOutcome holds the outcome of h's next send at Machine.sendAsked, the moment that, in the
// daemon, follows the goroutine's write of the send's result to the worker lane. waitAsked returns
// once the send's goroutine is held there, and release lets the outcome reach the machine.
func holdSendOutcome(t *testing.T, h *harness) (waitAsked, release func()) {
	t.Helper()
	asked, outcome := make(chan struct{}), make(chan struct{})
	var once sync.Once
	h.m.sendAsked = func() { once.Do(func() { close(asked); <-outcome }) }
	waitAsked = func() {
		t.Helper()
		select {
		case <-asked:
		case <-time.After(helperWait(t)):
			t.Fatal("the send's outcome never reached its last ask")
		}
	}
	return waitAsked, func() { close(outcome) }
}

// refuseUnawaited hands h's machine an unawaited refusal of the last send gated carried, of
// delivery sent, with outcome, on the connection later connections after the send's own. It goes
// straight to the machine: the harness's own post waits for every goroutine of the machine, a send
// held by holdSendOutcome among them.
func refuseUnawaited(t *testing.T, h *harness, gated *gatedConn, sent string, outcome runtime.Outcome, later uint64) {
	t.Helper()
	if err := h.m.Handle(h.ctx, StreamLateRefusal{Claim: testToken, DeliveryID: sent, SendID: gated.lastSend().ID,
		Error: "refused", Outcome: outcome, Unawaited: true, ConnSequence: gated.Sequence() + later}); err != nil {
		t.Fatalf("the refusal: %v", err)
	}
}

// The refusal of the held send (TestARefusalOfThePromptTheHandoffHeldTakesTheTaskBackAtOnce),
// reaching the machine before the send's outcome does: Oh My Pi refused the prompt once the handoff
// ended, before the send's goroutine handed its outcome over. Before the outcome the send is no held
// prompt yet, so the refusal is kept for it (Machine.refusedEarly), and the outcome that keeps the
// send as the held prompt reads it as that prompt's refusal (refused, readRefusedEarly): the task
// goes back unread at once, as when the refusal comes after the outcome (the rows "after the
// outcome"). A refusal the fence dropped for coming first would leave the task to the wait for the
// held prompt's turn, which sends it again under the refused prompt's id. A refusal read while the
// machine's compaction still runs finds the claim working, so it is the agent's busy answer
// whatever its code (agentRefusalOutcome), and charged nothing, in either order. The row "marked"
// sets the task's read mark to its own id by hand: no path is known to leave it so while a send is
// in flight (the shim answers a restart's re-send of an acknowledged task itself), but the fence
// would admit a refusal of that id as the one naming the mark, so it keeps a refusal of the send in
// flight before that check, and the order decides nothing in that state either.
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
			waitAsked, releaseOutcome := holdSendOutcome(t, h)
			endCompaction := func() {
				release()
				if err := <-compacted; err != nil {
					t.Fatalf("compact: %v", err)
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
			waitAsked()
			if !tc.compactionRuns {
				endCompaction()
			}
			if !tc.afterOutcome {
				if tc.marked {
					h.m.mu.Lock()
					h.m.claim.Pending.MarkedBy = sent
					h.m.mu.Unlock()
				}
				refuseUnawaited(t, h, gated, sent, tc.outcome, tc.later)
				if c := h.claim(); c.Pending == nil || c.Pending.ID != sent {
					t.Fatalf("with the send's outcome still to come the refusal left the claim holding %+v, want %s pending", c.Pending, sent)
				}
			}
			// The outcome keeps the send as the task's held prompt.
			releaseOutcome()
			h.m.Wait()
			if tc.afterOutcome {
				refuseUnawaited(t, h, gated, sent, tc.outcome, tc.later)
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
			// The late refusal's row runs inside the outcome's when the refusal came first
			// (readRefusedEarly), and its ends are checked there under its own name.
			if logs := h.logs.String(); strings.Contains(logs, errOutsideRow.Error()) {
				t.Fatalf("a row moved the claim outside its ends:\n%s", logs)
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

// A send its connection acknowledged, and Oh My Pi's refusal of that prompt, replayed by the shim
// on a later connection, reaching the machine before the send's outcome does. The acknowledgement
// marks the task read, and the refusal says the prompt never ran, so the mark goes
// (refusedElsewhere), whichever came first: the refusal is kept for the outcome
// (Machine.refusedEarly) and read once the acknowledgement is decided (acked, readRefusedEarly). A
// refusal dropped for coming first would leave the task marked read by a prompt that never ran.
func TestAReplayedRefusalOfAnAcknowledgedSendClearsTheMarkInEitherOrder(t *testing.T) {
	for _, tc := range []struct {
		name         string
		afterOutcome bool
	}{
		{name: "before the outcome"},
		{name: "after the outcome", afterOutcome: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.reach(StateReady)
			gated := newGatedConn()
			h.conns.Register(testToken, gated)
			waitAsked, releaseOutcome := holdSendOutcome(t, h)
			if err := h.m.Handle(h.ctx, RequestDeliver{Claim: testToken, Task: "the task", Generation: 7}); err != nil {
				t.Fatal(err)
			}
			sent := waitFor(t, "the send", gated.entered)
			gated.release <- struct{}{}
			waitAsked()
			if !tc.afterOutcome {
				refuseUnawaited(t, h, gated, sent, runtime.OutcomeAgentBusy, 1)
			}
			releaseOutcome()
			h.m.Wait()
			if tc.afterOutcome {
				refuseUnawaited(t, h, gated, sent, runtime.OutcomeAgentBusy, 1)
				h.m.Wait()
			}
			if p := h.pending(); p.ID != sent || !p.DeliveredAt.IsZero() || p.MarkedBy != "" {
				t.Fatalf("after the acknowledgement and the refusal the claim holds %+v, want %s pending with no read mark", p, sent)
			}
		})
	}
}

// A send whose turn started, and confirmed the task, before the send's acknowledgement reached the
// machine (ackedInTurn), and Oh My Pi's refusal of that send, replayed by the shim on a later
// connection, reaching the machine before the acknowledgement does. The turn was not the send's
// own, and the task was not sent through the refusal's connection or a newer one, so the refusal
// takes the confirmation back (takesBackConfirmed), and the task goes back unread under a new id,
// in either order: ackedInTurn reads the kept refusal once the acknowledgement is decided, as acked
// does.
func TestAReplayedRefusalOfASendAcknowledgedInItsTurnTakesTheConfirmationBackInEitherOrder(t *testing.T) {
	for _, tc := range []struct {
		name         string
		afterOutcome bool
	}{
		{name: "before the outcome"},
		{name: "after the outcome", afterOutcome: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.reach(StateReady)
			gated := newGatedConn()
			h.conns.Register(testToken, gated)
			waitAsked, releaseOutcome := holdSendOutcome(t, h)
			if err := h.m.Handle(h.ctx, RequestDeliver{Claim: testToken, Task: "the task", Generation: 7}); err != nil {
				t.Fatal(err)
			}
			sent := waitFor(t, "the send", gated.entered)
			gated.release <- struct{}{}
			waitAsked()
			// The turn starts, and confirms the task, before the acknowledgement reaches the machine.
			if err := h.m.Handle(h.ctx, StreamTurnStart{Claim: testToken, DeliveryID: sent}); err != nil {
				t.Fatalf("the turn's start: %v", err)
			}
			if c := h.claim(); c.Pending == nil || c.Pending.ConfirmedAt.IsZero() {
				t.Fatalf("the turn's start left the claim holding %+v, want the task confirmed", c.Pending)
			}
			if !tc.afterOutcome {
				refuseUnawaited(t, h, gated, sent, runtime.OutcomeAgentBusy, 1)
			}
			releaseOutcome()
			h.m.Wait()
			if tc.afterOutcome {
				refuseUnawaited(t, h, gated, sent, runtime.OutcomeAgentBusy, 1)
				h.m.Wait()
			}
			if c := h.claim(); c.Pending == nil || c.Pending.ID == sent || !c.Pending.ConfirmedAt.IsZero() {
				t.Fatalf("after the acknowledgement and the refusal the claim holds %+v, want the task taken back unconfirmed under a new id", c.Pending)
			}
		})
	}
}
