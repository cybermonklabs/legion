package supervise

import (
	"context"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type dropConn struct {
	*fake.Conn
	entered chan string
	release chan struct{}
	mu      sync.Mutex
	shut    bool
	sent    []string
}

func newDropConn() *dropConn {
	return &dropConn{Conn: fake.NewConn(), entered: make(chan string, 8), release: make(chan struct{}, 8), shut: true}
}

func (c *dropConn) Prompt(ctx context.Context, send runtime.Send, message string) error {
	c.mu.Lock()
	c.sent = append(c.sent, send.Delivery)
	shut := c.shut
	c.mu.Unlock()
	if shut {
		c.entered <- send.Delivery
		select {
		case <-c.release:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return c.Conn.Prompt(ctx, send, message)
}

func (c *dropConn) open() {
	c.Conn.FailPrompt(nil)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.shut = false
}

func (c *dropConn) prompted() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.sent)
}

type dropRig struct {
	h     *harness
	conn  *dropConn
	sent  string
	fence *lookFence
}

var dropLook = CheckLook{Look: 1, OpenedAt: time.Date(2026, 11, 27, 10, 0, 0, 0, time.UTC)}

const dropLookID = "LOOKID00000000000000000001"

func droppedTask() RequestDeliver {
	return RequestDeliver{Claim: testToken, ID: "outbox:41", Row: 41, Task: "Implement the plan. Issue: LEGION-209. Phase: implementing.",
		Phase: phase.Implementing, Generation: 7, Entry: 1}
}

func dropLookTask() RequestDeliver {
	return RequestDeliver{Claim: testToken, ID: "outbox:1", Row: 1, Task: "Production check of LEGION-209 (look 1).",
		Generation: 1, CheckLook: dropLook, LookID: dropLookID}
}

func dropAskFirst(h *harness) bool {
	h.m.mu.Lock()
	defer h.m.mu.Unlock()
	return h.m.askFirst
}

func restoredUnconfirmed(t *testing.T, task RequestDeliver, waits *atomic.Bool, tune ...func(*harness)) *dropRig {
	t.Helper()
	h := newBareHarness(t)
	old := newDropConn()
	news := &designNewsAnswer{task: task.Task, news: task.News}
	fence := &lookFence{}
	h.deps.DesignNews = news.answer
	h.deps.LookHolds = fence.holds
	h.deps.Paused = func() (int64, bool) { return 1, waits.Load() }
	if task.CheckLook.Look > 0 {
		fence.open(task.CheckLook, task.LookID)
	}
	for _, set := range tune {
		set(h)
	}
	c := queuedClaim()
	if err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	h.reach(StateRegistered)
	h.must(task)
	h.conns.Register(h.token, old)
	if err := h.m.Handle(h.ctx, RequestReady{Claim: h.token, Generation: h.generation(), Session: session}); err != nil {
		t.Fatal(err)
	}
	sent := testwait.ReceiveWithin(t, helperWait(t), "the ready's send", "no send", old.entered)
	waits.Store(true)
	h.clock.dropAll()
	h.start(h.store.load(h.token))
	next := newDropConn()
	h.conns.Register(h.token, next)
	if cl := h.claim(); cl.State != StateReady || cl.Pending == nil || !cl.Pending.ConfirmedAt.IsZero() || !dropAskFirst(h) {
		t.Fatalf("setup: after the restart the claim is %s holding %+v with askFirst %t", cl.State, cl.Pending, dropAskFirst(h))
	}
	if err := h.m.Handle(h.ctx, StreamHello{Claim: h.token, Generation: h.generation()}); err != nil {
		t.Fatal(err)
	}
	h.settle(h.m)
	if got := next.prompted(); len(got) != 0 || !dropAskFirst(h) {
		t.Fatalf("setup: the hello sent %v with askFirst %t", got, dropAskFirst(h))
	}
	return &dropRig{h: h, conn: next, sent: sent, fence: fence}
}

func (r *dropRig) compact(t *testing.T) (func(), chan error) {
	t.Helper()
	release := r.conn.HoldCompact()
	compacted := make(chan error, 1)
	go func() { compacted <- r.h.m.Compact(r.h.ctx, testCompactInstructions) }()
	testwait.WithinPolling(t, 5*time.Second, time.Millisecond, "the claim taken for its compaction", func() bool {
		return r.h.m.View().Claim.Compacting && r.conn.CompactsHeld() > 0
	})
	return release, compacted
}

func dropSweep(h *harness) RuntimeObservation {
	return RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Alive, At: h.clock.Now()}}
}

func repairOwedDrop(t *testing.T, h *harness) {
	t.Helper()
	h.store.fail("RetireDelivery", nil)
	h.advance(testProbe + testProbe/2)
	_ = h.m.Handle(h.ctx, dropSweep(h))
	h.settle(h.m)
	if mp, sp := h.claim().Pending, h.store.load(h.token).Pending; mp != nil || sp != nil {
		t.Fatalf("setup: after the repair sweep the claim holds %+v in memory and %+v in the store", mp, sp)
	}
}

func nextTaskSentByItsOwnSend(t *testing.T, r *dropRig, when string) {
	t.Helper()
	p := r.h.claim().Pending
	if p == nil || !slices.Contains(r.conn.prompted(), p.ID) {
		t.Fatalf("%s the next task %s (confirmed %t) was never sent (the connection was sent %v)",
			when, pendingID(p), p != nil && !p.ConfirmedAt.IsZero(), r.conn.prompted())
	}
}

func TestTheQuestionARestartArmedEndsWithATaskDroppedUnderACompaction(t *testing.T) {
	t.Run("the workflow stops the task's phase under the compaction", func(t *testing.T) {
		var waits atomic.Bool
		task := droppedTask()
		r := restoredUnconfirmed(t, task, &waits)
		h := r.h
		release, compacted := r.compact(t)
		retired, err := h.m.RetireStoppedTask(h.ctx, task.Phase, task.Generation, task.Entry)
		if err != nil || !retired || h.claim().Pending != nil {
			t.Fatalf("setup: RetireStoppedTask under the compaction = %t, %v with pending %+v", retired, err, h.claim().Pending)
		}
		if err := h.m.Handle(h.ctx, RequestDeliver{Claim: h.token, Task: "next task after the dropped phase task"}); err != nil {
			t.Fatalf("setup: the next task = %v", err)
		}
		waits.Store(false)
		r.conn.SetStreaming(true)
		r.conn.open()
		release()
		testwait.ReceiveWithin(t, helperWait(t), "the compaction's end", "Machine.Compact did not return", compacted)
		h.settle(h.m)
		nextTaskSentByItsOwnSend(t, r, "after the compaction's end")
	})
	t.Run("the look ends under the compaction", func(t *testing.T) {
		var waits atomic.Bool
		r := restoredUnconfirmed(t, dropLookTask(), &waits)
		h := r.h
		release, compacted := r.compact(t)
		r.fence.end()
		retired, err := h.m.RetireLookTask(h.ctx, dropLook, false)
		if err != nil || !retired || h.claim().Pending != nil {
			t.Fatalf("setup: RetireLookTask under the compaction = %t, %v with pending %+v", retired, err, h.claim().Pending)
		}
		if err := h.m.Handle(h.ctx, RequestDeliver{Claim: h.token, Task: "next task after the dropped look task"}); err != nil {
			t.Fatalf("setup: the next task = %v", err)
		}
		waits.Store(false)
		r.conn.SetStreaming(true)
		r.conn.open()
		release()
		testwait.ReceiveWithin(t, helperWait(t), "the compaction's end", "Machine.Compact did not return", compacted)
		h.settle(h.m)
		nextTaskSentByItsOwnSend(t, r, "after the compaction's end")
	})
}

func TestTheQuestionARestartArmedEndsWithATaskWhoseDropIsOwed(t *testing.T) {
	t.Run("the workflow stops the task's phase", func(t *testing.T) {
		var waits atomic.Bool
		task := droppedTask()
		r := restoredUnconfirmed(t, task, &waits)
		h := r.h
		h.store.fail("RetireDelivery", brokenConnection())
		retired, err := h.m.RetireStoppedTask(h.ctx, task.Phase, task.Generation, task.Entry)
		if err == nil || retired || h.claim().Pending != nil {
			t.Fatalf("setup: RetireStoppedTask over a broken connection = %t, %v with pending %+v", retired, err, h.claim().Pending)
		}
		waits.Store(false)
		repairOwedDrop(t, h)
		r.conn.SetStreaming(true)
		r.conn.open()
		if err := h.m.Handle(h.ctx, RequestDeliver{Claim: h.token, Task: "next task after the owed drop"}); err != nil {
			t.Fatalf("setup: the next task = %v", err)
		}
		h.settle(h.m)
		nextTaskSentByItsOwnSend(t, r, "after the next task")
	})
	t.Run("the issue leaves the task's phase", func(t *testing.T) {
		var waits, holds atomic.Bool
		holds.Store(true)
		r := restoredUnconfirmed(t, droppedTask(), &waits, func(h *harness) {
			h.deps.StepStands = func(context.Context, Claim, Delivery) (bool, error) { return holds.Load(), nil }
		})
		h := r.h
		holds.Store(false)
		waits.Store(false)
		h.store.fail("RetireDelivery", brokenConnection())
		err := h.m.Handle(h.ctx, dropSweep(h))
		h.settle(h.m)
		if err == nil || h.claim().Pending != nil {
			t.Fatalf("setup: the sweep's drop over a broken connection = %v with pending %+v", err, h.claim().Pending)
		}
		repairOwedDrop(t, h)
		r.conn.SetStreaming(true)
		r.conn.open()
		if err := h.m.Handle(h.ctx, RequestDeliver{Claim: h.token, Task: "next task after the owed drop"}); err != nil {
			t.Fatalf("setup: the next task = %v", err)
		}
		h.settle(h.m)
		nextTaskSentByItsOwnSend(t, r, "after the next task")
	})
	t.Run("the look ends", func(t *testing.T) {
		var waits atomic.Bool
		r := restoredUnconfirmed(t, dropLookTask(), &waits)
		h := r.h
		r.fence.end()
		h.store.fail("RetireDelivery", brokenConnection())
		retired, err := h.m.RetireLookTask(h.ctx, dropLook, false)
		if err == nil || retired || h.claim().Pending != nil {
			t.Fatalf("setup: RetireLookTask over a broken connection = %t, %v with pending %+v", retired, err, h.claim().Pending)
		}
		waits.Store(false)
		repairOwedDrop(t, h)
		r.conn.SetStreaming(true)
		r.conn.open()
		if err := h.m.Handle(h.ctx, RequestDeliver{Claim: h.token, Task: "next task after the owed drop"}); err != nil {
			t.Fatalf("setup: the next task = %v", err)
		}
		h.settle(h.m)
		nextTaskSentByItsOwnSend(t, r, "after the next task")
	})
}
