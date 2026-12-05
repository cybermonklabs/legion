package supervise

import (
	"errors"
	"slices"
	"sync/atomic"
	"testing"
)

// The question a restart arms (askFirst) does not outlive the task it was armed for. A prompt's
// result that confirms the task leaves that question armed on a claim working outside a compaction
// (promptResulted), where the question is the turn's. Under a compaction the claim is working too,
// but the question is the task's: left armed there, it would outlive the task once the compaction
// gives the claim back idle and the task retires as served, and the next task would meet it: the
// agent's own turn would be taken for that task's (sendPending's askAgent), so the task would be
// confirmed and retired as served with no prompt of it ever sent.

// compactionAskFirst is the machine's askFirst, read under its lock.
func compactionAskFirst(h *harness) bool {
	h.m.mu.Lock()
	defer h.m.mu.Unlock()
	return h.m.askFirst
}

// TestTheQuestionARestartArmedEndsWithATaskARetiredCompactionServed: a production check look's
// task is sent, and the daemon restarts before its acknowledgement, so the restored ready claim
// holds the task unconfirmed with the restart's question armed; the hello sends nothing while the
// daemon holds the task for a reason of its own (Deps.DeliveryWaits). The session is compacted.
// Under the compaction the earlier prompt's turn runs and ends, and its result confirms the task.
// The compaction's end gives the claim back idle, and the task retires as served. Then the daemon's
// reason ends, the agent runs a turn of its own, and the next task comes: it must go to the agent
// by a send of its own.
func TestTheQuestionARestartArmedEndsWithATaskARetiredCompactionServed(t *testing.T) {
	var waits atomic.Bool
	r := sendOut(t, queuedClaim(), lookTask(), func(h *harness) {
		h.deps.DeliveryWaits = func(Claim) error {
			if waits.Load() {
				return errors.New("the daemon holds the claim's task for a reason of its own")
			}
			return nil
		}
	})
	waits.Store(true)
	h := r.h

	// The daemon restarts while the send waits at the old connection's gate.
	h.clock.dropAll()
	h.start(h.store.load(h.token))
	next := newStandIn()
	h.conns.Register(h.token, next)
	if p := h.claim().Pending; p == nil || !p.ConfirmedAt.IsZero() || !p.DeliveredAt.IsZero() || !compactionAskFirst(h) {
		t.Fatalf("after the restart the claim holds %+v with askFirst %t, want the look's task unconfirmed, unacknowledged and the question armed: this test proves nothing",
			p, compactionAskFirst(h))
	}
	r.handle(StreamHello{Claim: h.token, Generation: h.generation()})
	h.settle(h.m)
	if sent := next.prompted(); len(sent) != 0 || !compactionAskFirst(h) {
		t.Fatalf("the hello sent %v with askFirst %t, want nothing sent and the question armed: this test proves nothing", sent, compactionAskFirst(h))
	}

	rr := &heldRig{h: h, conn: next, sent: r.sent, news: r.news, fence: r.fence}
	release, compacted := rr.compact(t)
	rr.handle(StreamTurnStart{Claim: h.token}) // the earlier prompt's turn, admitted under the handoff
	rr.handle(StreamTurnEnd{Claim: h.token})
	rr.handle(StreamPromptResult{Claim: h.token, DeliveryID: r.sent, AgentInvoked: true})
	if p := h.claim().Pending; p == nil || p.ConfirmedAt.IsZero() {
		t.Fatalf("after the result the claim holds %+v, want the task confirmed from its result: this test proves nothing", p)
	}
	rr.endCompaction(t, release, compacted)
	h.settle(h.m)
	if p := h.claim().Pending; p != nil {
		t.Fatalf("after the compaction's end the claim holds %+v, want the look's task retired as served: this test proves nothing", p)
	}

	// The daemon's reason ends, and the agent runs a turn of its own (an Envoy follow-up).
	waits.Store(false)
	next.SetStreaming(true)
	next.open()
	task := RequestDeliver{Claim: h.token, Task: "look at the production check"}
	if err := h.m.Handle(h.ctx, task); err != nil {
		t.Fatalf("the next task = %v, want it queued", err)
	}
	h.settle(h.m)
	p := h.claim().Pending
	if p == nil || !slices.Contains(next.prompted(), p.ID) {
		h.mustQuiet(StreamTurnEnd{Claim: h.token}) // the agent's own turn ends
		c := h.claim()
		t.Fatalf("the next task %s was never sent (the connection was sent %v): the question the restart armed, left armed past the retirement, took the agent's own turn for it; at the end of that turn the claim holds %s and the delivery writes are %v",
			pendingID(p), next.prompted(), pendingID(c.Pending), h.store.deliveryLog())
	}
}
