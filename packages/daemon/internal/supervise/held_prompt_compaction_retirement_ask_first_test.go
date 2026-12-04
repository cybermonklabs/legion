package supervise

import (
	"errors"
	"slices"
	"sync/atomic"
	"testing"
)

// A red test of the tester's (dispatch://INFRA-7662, R3 and R4), beside
// TestTheQuestionARestartArmedEndsWithATaskARetiredCompactionServed: the question a restart arms
// (askFirst), left armed by a prompt's result that confirmed the task while the claim was working
// for a compaction (promptResulted), must end with that task however the task leaves, not only
// where settle retires it. Here the task leaves by queue's retirement of a confirmed task, which a
// newer task makes under the compaction, and by a retirement at the compaction's end whose write
// the store owes. In each, the next task must go to the agent by a send of its own, and never be
// taken for the agent's own turn (sendPending's askAgent) and retired as served unsent.

// retirementAskFirst is the machine's askFirst, read under its lock.
func retirementAskFirst(h *harness) bool {
	h.m.mu.Lock()
	defer h.m.mu.Unlock()
	return h.m.askFirst
}

// compactedAfterARestart is a production check look's task whose send was out when the daemon
// restarted (unconfirmed, unacknowledged, the restart's question armed), held unsent through the
// hello by a reason of the daemon's own (Deps.DeliveryWaits, while waits holds), then a compaction
// under which the earlier prompt's turn runs and ends, and its result confirms the task while the
// claim is working for the compaction. It answers the rig over the restored connection and the
// compaction's release and answer channel.
func compactedAfterARestart(t *testing.T, waits *atomic.Bool) (r *heldRig, release func(), compacted chan error) {
	t.Helper()
	old := sendOut(t, queuedClaim(), lookTask(), func(h *harness) {
		h.deps.DeliveryWaits = func(Claim) error {
			if waits.Load() {
				return errors.New("the daemon holds the claim's task for a reason of its own")
			}
			return nil
		}
	})
	waits.Store(true)
	h := old.h
	h.clock.dropAll()
	h.start(h.store.load(h.token))
	next := newStandIn()
	h.conns.Register(h.token, next)
	old.handle(StreamHello{Claim: h.token, Generation: h.generation()})
	h.settle(h.m)
	if sent := next.prompted(); len(sent) != 0 || !retirementAskFirst(h) {
		t.Fatalf("the hello sent %v with askFirst %t, want nothing sent and the question armed: this test proves nothing", sent, retirementAskFirst(h))
	}
	r = &heldRig{h: h, conn: next, sent: old.sent, news: old.news, fence: old.fence}
	release, compacted = r.compact(t)
	r.handle(StreamTurnStart{Claim: h.token})
	r.handle(StreamTurnEnd{Claim: h.token})
	r.handle(StreamPromptResult{Claim: h.token, DeliveryID: r.sent, AgentInvoked: true})
	if p := h.claim().Pending; p == nil || p.ConfirmedAt.IsZero() {
		t.Fatalf("after the result under the compaction the claim holds %+v, want the task confirmed: this test proves nothing", p)
	}
	return r, release, compacted
}

// sentByItsOwnSend fails unless the pending task went to the agent by a prompt of its own.
func sentByItsOwnSend(t *testing.T, r *heldRig, when string) {
	t.Helper()
	h := r.h
	p := h.claim().Pending
	if p == nil || !slices.Contains(r.conn.prompted(), p.ID) {
		confirmed := p != nil && !p.ConfirmedAt.IsZero()
		h.mustQuiet(StreamTurnEnd{Claim: h.token}) // the agent's own turn ends
		t.Fatalf("%s the next task %s (confirmed %t) was never sent (the connection was sent %v): the question the restart armed outlived the task it was armed for and took the agent's own turn for this one; at the end of that turn the claim holds %s and the delivery writes are %v",
			when, pendingID(p), confirmed, r.conn.prompted(), pendingID(h.claim().Pending), h.store.deliveryLog())
	}
}

func TestTheQuestionARestartArmedEndsOnEveryRetirementAfterACompaction(t *testing.T) {
	t.Run("a newer task retires the confirmed task under the compaction", func(t *testing.T) {
		var waits atomic.Bool
		r, release, compacted := compactedAfterARestart(t, &waits)
		h := r.h
		if err := h.m.Handle(h.ctx, RequestDeliver{Claim: h.token, Task: "look at the production check"}); err != nil {
			t.Fatalf("the newer task under the compaction = %v, want it queued", err)
		}
		if p := h.claim().Pending; p == nil || p.ID == r.sent {
			t.Fatalf("after the newer task the claim holds %+v, want the newer task pending: this test proves nothing", p)
		}
		waits.Store(false)
		r.conn.SetStreaming(true) // a turn of the agent's own, admitted at the handoff's end
		r.conn.open()
		r.endCompaction(t, release, compacted)
		h.settle(h.m)
		sentByItsOwnSend(t, r, "after the compaction's end")
	})

	t.Run("the retirement at the compaction's end is owed to the store", func(t *testing.T) {
		var waits atomic.Bool
		r, release, compacted := compactedAfterARestart(t, &waits)
		h := r.h
		waits.Store(false)
		h.store.fail("RetireDelivery", brokenConnection())
		r.endCompaction(t, release, compacted)
		h.settle(h.m)
		h.store.fail("RetireDelivery", nil)
		h.advance(testProbe + testProbe/2)
		_ = h.m.Handle(h.ctx, h.sweep())
		h.settle(h.m)
		if p := h.claim().Pending; p != nil {
			t.Fatalf("after the sweep the claim holds %+v, want the look's task retired: this test proves nothing", p)
		}
		r.conn.SetStreaming(true) // a turn of the agent's own
		r.conn.open()
		if err := h.m.Handle(h.ctx, RequestDeliver{Claim: h.token, Task: "look at the production check"}); err != nil {
			t.Fatalf("the next task = %v, want it queued", err)
		}
		h.settle(h.m)
		sentByItsOwnSend(t, r, "after the next task")
	})
}
