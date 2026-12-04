package supervise

import (
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"testing"
)

// Red tests for two gaps in the question a daemon restart arms (Machine.askFirst) when a pending
// delivery is dropped rather than sent (answerAskFirstAfterDrop):
//
//  1. A task dropped under this daemon's compaction (RetireStoppedTask or RetireLookTask while the
//     claim is working for the compaction): answerAskFirstAfterDrop returns at its state check
//     without clearing askFirst, so at the compaction's end the next task meets the armed question
//     and is confirmed by the agent's own turn without ever being sent.
//  2. A drop whose retirement write the store owes (RetireDelivery fails with brokenConnection()):
//     retirePending drops the task from memory and returns the error, and its callers return that
//     error before calling answerAskFirstAfterDrop; the repair later lands the retirement without
//     answering the question, so the next task meets askFirst still armed and is confirmed without
//     ever being sent.

// dropAskFirst is the machine's askFirst, read under its lock.
func dropAskFirst(h *harness) bool {
	h.m.mu.Lock()
	defer h.m.mu.Unlock()
	return h.m.askFirst
}

// restoredHeldUnconfirmed sends task out, restarts the machine over the stored claim while the
// send waits at the old connection's gate, registers a fresh stand-in connection, and runs the
// shim's hello while Deps.DeliveryWaits holds the task unsent (while waits is true). The restored
// claim is ready holding task unconfirmed with askFirst armed and nothing sent on the new
// connection.
func restoredHeldUnconfirmed(t *testing.T, task RequestDeliver, waits *atomic.Bool, tune ...func(*harness)) *heldRig {
	t.Helper()
	opts := append([]func(*harness){func(h *harness) {
		h.deps.DeliveryWaits = func(Claim) error {
			if waits.Load() {
				return errors.New("the daemon holds the claim's task for a reason of its own")
			}
			return nil
		}
	}}, tune...)
	old := sendOut(t, queuedClaim(), task, opts...)
	waits.Store(true)
	h := old.h
	h.clock.dropAll()
	h.start(h.store.load(h.token))
	next := newStandIn()
	h.conns.Register(h.token, next)
	if c := h.claim(); c.State != StateReady || c.Pending == nil || !c.Pending.ConfirmedAt.IsZero() || !dropAskFirst(h) {
		t.Fatalf("after the restart the claim is %s holding %+v with askFirst %t, want ready with the task unconfirmed and the question armed: this test proves nothing",
			c.State, c.Pending, dropAskFirst(h))
	}
	old.handle(StreamHello{Claim: h.token, Generation: h.generation()})
	h.settle(h.m)
	if sent := next.prompted(); len(sent) != 0 || !dropAskFirst(h) {
		t.Fatalf("the hello sent %v with askFirst %t, want nothing sent and the question armed: this test proves nothing", sent, dropAskFirst(h))
	}
	return &heldRig{h: h, conn: next, sent: old.sent, news: old.news, fence: old.fence}
}

// repairOwedDrop lets the store accept RetireDelivery again, runs a sweep after testProbe so the
// owed retirement lands, and fails with a setup guard unless the dropped task is gone from both
// memory and the store.
func repairOwedDrop(t *testing.T, h *harness) {
	t.Helper()
	h.store.fail("RetireDelivery", nil)
	h.advance(testProbe + testProbe/2)
	_ = h.m.Handle(h.ctx, h.sweep())
	h.settle(h.m)
	if mp, sp := h.claim().Pending, h.store.load(h.token).Pending; mp != nil || sp != nil {
		t.Fatalf("after the repair sweep the claim holds %+v in memory and %+v in the store, want the dropped task gone: this test proves nothing", mp, sp)
	}
}

// nextTaskSentByItsOwnSend fails unless the pending task Q went to the agent by a prompt of its
// own (its id is among the connection's prompted ids).
func nextTaskSentByItsOwnSend(t *testing.T, r *heldRig, when string) {
	t.Helper()
	h := r.h
	p := h.claim().Pending
	if p == nil || !slices.Contains(r.conn.prompted(), p.ID) {
		confirmed := p != nil && !p.ConfirmedAt.IsZero()
		h.mustQuiet(StreamTurnEnd{Claim: h.token}) // the agent's own turn ends
		t.Fatalf("%s the next task %s (confirmed %t) was never sent (the connection was sent %v): the question the restart armed outlived the dropped task and took the agent's own turn for this one; at the end of that turn the claim holds %s and the delivery writes are %v",
			when, pendingID(p), confirmed, r.conn.prompted(), pendingID(h.claim().Pending), h.store.deliveryLog())
	}
}

func TestTheQuestionARestartArmedEndsWithATaskDroppedUnderACompaction(t *testing.T) {
	t.Run("the workflow stops the task's phase under the compaction", func(t *testing.T) {
		var waits atomic.Bool
		task := heldTask()
		r := restoredHeldUnconfirmed(t, task, &waits)
		h := r.h

		release, compacted := r.compact(t)
		retired, err := h.m.RetireStoppedTask(h.ctx, task.Phase, task.Generation, task.Entry)
		if err != nil || !retired || h.claim().Pending != nil {
			t.Fatalf("RetireStoppedTask under the compaction = %t, %v with pending %+v, want the task dropped: this test proves nothing",
				retired, err, h.claim().Pending)
		}

		if err := h.m.Handle(h.ctx, RequestDeliver{Claim: h.token, Task: "next task after the dropped phase task"}); err != nil {
			t.Fatalf("the next task under the compaction = %v, want it queued", err)
		}
		if p := h.claim().Pending; p == nil || p.ID == r.sent || !p.ConfirmedAt.IsZero() {
			t.Fatalf("after queuing the next task under the compaction the claim holds %+v, want the next task pending and unconfirmed: this test proves nothing", p)
		}

		waits.Store(false)
		r.conn.SetStreaming(true) // a turn of the agent's own, admitted at the handoff's end
		r.conn.open()
		r.endCompaction(t, release, compacted)
		h.settle(h.m)
		nextTaskSentByItsOwnSend(t, r, "after the compaction's end")
	})

	t.Run("the look ends under the compaction", func(t *testing.T) {
		var waits atomic.Bool
		r := restoredHeldUnconfirmed(t, lookTask(), &waits)
		h := r.h

		release, compacted := r.compact(t)
		r.fence.end()
		retired, err := h.m.RetireLookTask(h.ctx, heldLook, false)
		if err != nil || !retired || h.claim().Pending != nil {
			t.Fatalf("RetireLookTask under the compaction = %t, %v with pending %+v, want the look task dropped: this test proves nothing",
				retired, err, h.claim().Pending)
		}

		if err := h.m.Handle(h.ctx, RequestDeliver{Claim: h.token, Task: "next task after the dropped look task"}); err != nil {
			t.Fatalf("the next task under the compaction = %v, want it queued", err)
		}
		if p := h.claim().Pending; p == nil || p.ID == r.sent || !p.ConfirmedAt.IsZero() {
			t.Fatalf("after queuing the next task under the compaction the claim holds %+v, want the next task pending and unconfirmed: this test proves nothing", p)
		}

		waits.Store(false)
		r.conn.SetStreaming(true) // a turn of the agent's own, admitted at the handoff's end
		r.conn.open()
		r.endCompaction(t, release, compacted)
		h.settle(h.m)
		nextTaskSentByItsOwnSend(t, r, "after the compaction's end")
	})
}

func TestTheQuestionARestartArmedEndsWithATaskWhoseDropIsOwed(t *testing.T) {
	t.Run("the workflow stops the task's phase", func(t *testing.T) {
		var waits atomic.Bool
		task := heldTask()
		r := restoredHeldUnconfirmed(t, task, &waits)
		h := r.h

		h.store.fail("RetireDelivery", brokenConnection())
		retired, err := h.m.RetireStoppedTask(h.ctx, task.Phase, task.Generation, task.Entry)
		if err == nil || retired || h.claim().Pending != nil {
			t.Fatalf("RetireStoppedTask over a broken connection = %t, %v with pending %+v, want the drop owed in memory: this test proves nothing",
				retired, err, h.claim().Pending)
		}

		waits.Store(false)
		repairOwedDrop(t, h)

		r.conn.SetStreaming(true) // a turn of the agent's own
		r.conn.open()
		if err := h.m.Handle(h.ctx, RequestDeliver{Claim: h.token, Task: "next task after the owed RetireStoppedTask drop"}); err != nil {
			t.Fatalf("the next task = %v, want it queued", err)
		}
		h.settle(h.m)
		nextTaskSentByItsOwnSend(t, r, "after the next task")
	})

	t.Run("the issue leaves the task's phase", func(t *testing.T) {
		var waits, phaseHolds atomic.Bool
		phaseHolds.Store(true)
		r := restoredHeldUnconfirmed(t, heldTask(), &waits, func(h *harness) {
			h.deps.PhaseHolds = func(context.Context, Claim, Delivery) (bool, error) {
				return phaseHolds.Load(), nil
			}
		})
		h := r.h

		phaseHolds.Store(false)
		waits.Store(false)
		h.store.fail("RetireDelivery", brokenConnection())
		err := h.m.Handle(h.ctx, h.sweep())
		h.settle(h.m)
		if err == nil || h.claim().Pending != nil {
			t.Fatalf("sendPending's dropPending over a broken connection = %v with pending %+v, want the drop owed in memory: this test proves nothing",
				err, h.claim().Pending)
		}

		repairOwedDrop(t, h)

		r.conn.SetStreaming(true) // a turn of the agent's own
		r.conn.open()
		if err := h.m.Handle(h.ctx, RequestDeliver{Claim: h.token, Task: "next task after the owed dropPending drop"}); err != nil {
			t.Fatalf("the next task = %v, want it queued", err)
		}
		h.settle(h.m)
		nextTaskSentByItsOwnSend(t, r, "after the next task")
	})

	t.Run("the look ends", func(t *testing.T) {
		var waits atomic.Bool
		r := restoredHeldUnconfirmed(t, lookTask(), &waits)
		h := r.h

		r.fence.end()
		h.store.fail("RetireDelivery", brokenConnection())
		retired, err := h.m.RetireLookTask(h.ctx, heldLook, false)
		if err == nil || retired || h.claim().Pending != nil {
			t.Fatalf("RetireLookTask over a broken connection = %t, %v with pending %+v, want the drop owed in memory: this test proves nothing",
				retired, err, h.claim().Pending)
		}

		waits.Store(false)
		repairOwedDrop(t, h)

		r.conn.SetStreaming(true) // a turn of the agent's own
		r.conn.open()
		if err := h.m.Handle(h.ctx, RequestDeliver{Claim: h.token, Task: "next task after the owed RetireLookTask drop"}); err != nil {
			t.Fatalf("the next task = %v, want it queued", err)
		}
		h.settle(h.m)
		nextTaskSentByItsOwnSend(t, r, "after the next task")
	})

	t.Run("the update round ends", func(t *testing.T) {
		h := updateHarness(t, PodUpdateContract)
		h.inPod(testRoundPod)
		h.openUpdate(testRound, testReasons)
		ask := h.leftAsk(testRound)

		var waits atomic.Bool
		waits.Store(true)
		h.deps.DeliveryWaits = func(Claim) error {
			if waits.Load() {
				return errors.New("the daemon holds the claim's task for a reason of its own")
			}
			return nil
		}
		h.clock.dropAll()
		h.start(h.store.load(h.token))
		next := newStandIn()
		h.conns.Register(h.token, next)
		if c := h.claim(); c.State != StateReady || c.Pending == nil || c.Pending.ID != ask.ID || !c.Pending.ConfirmedAt.IsZero() || !dropAskFirst(h) {
			t.Fatalf("after the restart the claim is %s holding %+v with askFirst %t, want ready with the ask %s unconfirmed and the question armed: this test proves nothing",
				c.State, c.Pending, dropAskFirst(h), ask.ID)
		}
		if err := h.m.Handle(h.ctx, StreamHello{Claim: h.token, Generation: h.generation()}); err != nil {
			t.Fatalf("hello after restart: %v", err)
		}
		h.settle(h.m)
		if sent := next.prompted(); len(sent) != 0 || !dropAskFirst(h) {
			t.Fatalf("the hello sent %v with askFirst %t, want nothing sent and the question armed: this test proves nothing", sent, dropAskFirst(h))
		}
		r := &heldRig{h: h, conn: next, sent: ask.ID}

		h.store.fail("RetireDelivery", brokenConnection())
		err := h.m.Handle(h.ctx, PodUpdateEnded{Claim: h.token, Round: testRound})
		h.settle(h.m)
		if err == nil || h.claim().Pending != nil {
			t.Fatalf("PodUpdateEnded's dropUpdateTask over a broken connection = %v with pending %+v, want the drop owed in memory: this test proves nothing",
				err, h.claim().Pending)
		}

		waits.Store(false)
		repairOwedDrop(t, h)

		r.conn.SetStreaming(true) // a turn of the agent's own
		r.conn.open()
		if err := h.m.Handle(h.ctx, RequestDeliver{Claim: h.token, Task: "next task after the owed dropUpdateTask drop"}); err != nil {
			t.Fatalf("the next task = %v, want it queued", err)
		}
		h.settle(h.m)
		nextTaskSentByItsOwnSend(t, r, "after the next task")
	})
}
