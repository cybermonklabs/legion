package supervise

import (
	"errors"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
)

// A take that reaches a take claim working over the compaction a false death dropped, while the
// claim still waits for an answer about the work a restart left (askFirst), says that the worker's
// host is idle, so that working is over: the take idles the claim and forgets the dropped
// compaction (takeInTurn, clearLostCompaction), and a later running verdict gives the claim
// nothing back. The compaction is taken over a restored push row, which a numbered take row
// replaces while it runs; the gone verdict drops the compaction with the process
// (compactionLostProcess); the store does not answer the relaunch's lifecycle check, so the claim
// stands working over its process; and the compaction's end comes while the compaction is dropped
// and is kept on it (Machine.fence, compacting.ended). The first running verdict's write of what
// it cleared is owed, which ends that verdict before its give-back (judge, writeCleared,
// returnDroppedCompaction), so the claim still stands working over the dropped compaction when the
// worker's take reaches it. The take is accepted and idles the claim, and the next running verdict
// leaves it idle, in memory and in the store, with the take awaiting its turn.
//
// The negative control is takeInTurn without its call of clearLostCompaction: the next running
// verdict gives the claim back from the dropped compaction with its kept end (compactionOver),
// ready, as the compaction found it, though the take had idled it.
func TestTakeInTurnForgetsTheCompactionAFalseDeathDropped(t *testing.T) {
	h, finish := compactOverARestoredPushRow(t)
	replaceRestoredPushRow(h)
	dropCompactionAtFalseDeath(h, errUnanswered)
	finish(ErrCompactProcessGone)
	unavailable := brokenConnection()
	h.store.fail("PutClaim", unavailable)
	if err := h.handle(RuntimeObservation{Observation: runtime.Observation{
		Locator: h.locator(), Kind: runtime.Alive, At: h.clock.Now(),
	}}); !errors.Is(err, unavailable) {
		t.Fatalf("running verdict answered %v, want the owed write of what it cleared", err)
	}
	h.store.fail("PutClaim", nil)
	h.wantState(StateWorking)
	number := h.pending().Number
	h.mustTake()
	h.wantState(StateIdle)

	h.observe(runtime.Alive)

	h.wantNoCompactionGivenBack(StateIdle)
	for _, c := range []Claim{h.claim(), h.store.load(h.token)} {
		if p := c.Pending; p == nil || p.Number != number || !p.awaitsStart() {
			t.Errorf("after the running verdict the claim holds %+v, want task %d's take awaiting its turn", p, number)
		}
	}
}

// A streaming answer to a reconnect's ask over a take claim working for the compaction a false
// death dropped is a turn begun under that compaction: the answer records the turn's start and
// forgets the dropped compaction (answerView, compactionWithoutTurn, clearLostCompaction), so a
// later running verdict gives the claim nothing back and leaves it working for that turn. The
// compaction is taken over a restored push row, which a numbered take row replaces while it runs;
// the gone verdict drops the compaction with the process and the store does not answer the
// relaunch's lifecycle check, so the claim stands working over its process; and the compaction's
// end comes while the compaction is dropped and is kept on it (Machine.fence, compacting.ended).
// The connection then closes, and its probe finds the runtime uncertain, so the close makes no
// running verdict of its own (closed, judge). The reconnect's hello asks whether a turn runs
// (reconnectTake, askView), the agent answers that one does (turnAnswered), and the running
// verdict that follows leaves the claim working, in memory and in the store, with no compaction.
//
// The negative control is answerView without its call of clearLostCompaction: the running verdict
// gives the claim back from the dropped compaction with its kept end (returnDroppedCompaction,
// compactionOver), ready, as the compaction found it, under the turn the agent reported running.
func TestStreamingAnswerToAReconnectForgetsTheCompactionAFalseDeathDropped(t *testing.T) {
	h, finish := compactOverARestoredPushRow(t)
	replaceRestoredPushRow(h)
	dropCompactionAtFalseDeath(h, errUnanswered)
	finish(ErrCompactProcessGone)
	h.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Uncertain})
	h.reconnectLater()
	h.helloOf(true, true)
	h.answerAsk(true)
	h.wantState(StateWorking)

	h.observe(runtime.Alive)

	h.wantNoCompactionGivenBack(StateWorking)
}

// A streaming answer to a restart's ask (askFirst) over a take claim working for the compaction a
// false death dropped forgets that compaction (askTurnOver, clearLostCompaction), so a later
// running verdict gives the claim nothing back and leaves it working for the turn the agent is
// in. The claim keeps take bookkeeping by its plugin contract (takeClaim) and holds the restored
// push row, with no number: a hello reaches askTurnOver only over a claim with no numbered row
// (reconnectedMidTurn), since a numbered row's hello asks through reconnectTake and its answer
// reaches answerView, and the sweep asks a numbered row through askTurnOver (observe) only after
// its own running verdict has given the compaction back (judge, returnDroppedCompaction). The
// compaction is taken over that row, which carries the restart's ask into it; the gone verdict
// drops the compaction with the process and the store does not answer the relaunch's lifecycle
// check, so the claim stands working over its process; and the compaction's end comes while the
// compaction is dropped and is kept on it (Machine.fence, compacting.ended). The connection then
// closes, and its probe finds the runtime uncertain, so the close makes no running verdict of its
// own (closed, judge). The reconnect's hello asks the agent whether its turn is over, the agent
// answers that it is streaming, and the running verdict that follows leaves the claim working, in
// memory and in the store, with no compaction.
//
// The negative control is askTurnOver without its call of clearLostCompaction: the running verdict
// gives the claim back from the dropped compaction with its kept end (returnDroppedCompaction,
// compactionOver), ready, as the compaction found it, under the turn the agent said it is in.
func TestStreamingAnswerToARestartsAskForgetsTheCompactionAFalseDeathDropped(t *testing.T) {
	h, finish := compactOverARestoredPushRow(t)
	dropCompactionAtFalseDeath(h, errUnanswered)
	finish(ErrCompactProcessGone)
	h.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Uncertain})
	h.reconnectLater()
	h.helloOf(true, true)
	h.wantState(StateWorking)

	h.observe(runtime.Alive)

	h.wantNoCompactionGivenBack(StateWorking)
}

// wantNoCompactionGivenBack holds that the claim stands in state, in memory and in the store,
// reporting no compaction, and that no compaction's give-back ran (compactionOver's line).
func (h *takeHarness) wantNoCompactionGivenBack(state ClaimState) {
	h.t.Helper()
	for _, c := range []Claim{h.claim(), h.store.load(h.token)} {
		if c.State != state || c.Compacting {
			h.t.Errorf("after the running verdict the claim is %s, compacting=%t; want %s and no compaction",
				c.State, c.Compacting, state)
		}
	}
	if lines := h.logs.lines("the compaction of the claim's session is over"); len(lines) != 0 {
		h.t.Errorf("logged %q; want no compaction given back", lines)
	}
}
