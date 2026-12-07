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

// A push row (Number == 0) stays on main's push path for its whole life, on a claim whose plugin
// takes tasks too, and keeps main's rule for a false death during a compaction: a streaming answer
// to a restart's ask (askFirst) over the claim working for the compaction a false death dropped
// answers that ask and leaves the compaction dropped (askTurnOver), and the running verdict that
// follows gives the claim back from it with its kept end (returnDroppedCompaction, compactionOver),
// ready, as the compaction found it. The claim's plugin takes tasks (takeClaim) and the claim
// holds the restored push row; the compaction is taken over that row, which carries the restart's
// ask into it; the gone verdict drops the compaction with the process and the store does not
// answer the relaunch's lifecycle check, so the claim stands working over its process; and the
// compaction's end comes while the compaction is dropped and is kept on it (Machine.fence,
// compacting.ended). The connection then closes, and its probe finds the runtime uncertain, so the
// close makes no running verdict of its own (closed, judge). The reconnect's hello asks the agent
// whether its turn is over (reconnectedMidTurn), and the agent answers that it is streaming.
//
// The negative control is askTurnOver forgetting the dropped compaction at a streaming answer for
// every claim the take model keeps (keepsTakeBookkeeping, which takeClaim makes true for this push
// row): the running verdict then gives nothing back and leaves the claim working.
func TestStreamingAnswerToARestartsAskOverAPushRowLeavesTheDroppedCompactionToTheRunningVerdict(t *testing.T) {
	h, finish := compactOverARestoredPushRow(t)
	dropCompactionAtFalseDeath(h, errUnanswered)
	finish(ErrCompactProcessGone)
	h.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Uncertain})
	h.reconnectLater()
	h.helloOf(true, true)
	h.wantState(StateWorking)
	if c := h.claim(); c.PluginContract < testTakeContract || c.Pending == nil || c.Pending.Number != 0 {
		t.Fatalf("fixture: plugin contract %d, pending %+v; want a claim whose plugin takes tasks (%d) holding a push row",
			c.PluginContract, c.Pending, testTakeContract)
	}

	h.observe(runtime.Alive)

	for _, c := range []Claim{h.claim(), h.store.load(h.token)} {
		if c.State != StateReady || c.Compacting {
			t.Errorf("after the running verdict the claim is %s, compacting=%t; want ready and no compaction", c.State, c.Compacting)
		}
	}
	if lines := h.logs.lines("the compaction of the claim's session is over"); len(lines) != 1 {
		t.Errorf("logged %q; want the dropped compaction given back once", lines)
	}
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
