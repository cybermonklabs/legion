package supervise

import (
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
)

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

func refuseUnawaited(t *testing.T, h *harness, gated *gatedConn, sent string, outcome runtime.Outcome, later uint64) {
	t.Helper()
	if err := h.m.Handle(h.ctx, StreamLateRefusal{Claim: testToken, DeliveryID: sent, SendID: gated.lastSend().ID,
		Error: "refused", Outcome: outcome, Replayed: later != 0, Unanswered: later == 0, ConnSequence: gated.Sequence() + later}); err != nil {
		t.Fatalf("the refusal: %v", err)
	}
}

func TestARefusalOfTheHeldSendThatComesBeforeItsOutcomeTakesTheTaskBackAtOnce(t *testing.T) {
	for _, tc := range []struct {
		name           string
		outcome        runtime.Outcome
		later          uint64
		compactionRuns bool
		afterOutcome   bool
		marked         bool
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
			gated.release <- struct{}{}
			releaseEverySend(t, gated)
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
			if c.Pending == nil || c.Pending.ID != sent || !c.Pending.DeliveredAt.IsZero() {
				t.Fatalf("after the refusal and the outcome the claim holds %+v, want the task taken back unread under its own id %s", c.Pending, sent)
			}
			if _, held := h.m.heldPrompt(); held {
				t.Fatalf("after the refusal and the outcome the held prompt still stands; want it answered by its refusal")
			}
			if logs := h.logs.String(); strings.Contains(logs, errOutsideRow.Error()) {
				t.Fatalf("a row moved the claim outside its ends:\n%s", logs)
			}
			busy := tc.outcome == runtime.OutcomeAgentBusy || tc.compactionRuns
			wantTakenBack(t, c, before)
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
			sends := len(gated.Prompts())
			h.advance(2 * testRPC)
			h.m.Wait()
			wantNoSecondTakeBack(t, h, gated, c, sends)
		})
	}
}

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
			if c := h.claim(); c.Pending == nil || c.Pending.ID != sent || !c.Pending.ConfirmedAt.IsZero() || !c.Pending.DeliveredAt.IsZero() {
				t.Fatalf("after the acknowledgement and the refusal the claim holds %+v, want the task taken back unread and unconfirmed under its own id %s", c.Pending, sent)
			}
		})
	}
}
