package supervise

import (
	"slices"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
)

// The claim's lease is written in the claim write that comes before its send's goroutine starts
// (startSend), so the row holds it from the send's start on: a daemon start, and a rebuild after a
// refused claim write, read it off the row (build) whatever memory held.
func TestALeaseIsWrittenToTheClaimsRowBeforeItsSendStarts(t *testing.T) {
	t.Parallel()
	var released atomic.Int32
	h, _ := leaseHarness(t, &released)
	gated := newGatedConn()
	h.conns.Register(h.token, gated)
	if err := h.m.Handle(h.ctx, RequestDeliver{Claim: h.token, Task: "implement task a", Phase: phase.Implementing, Generation: 5}); err != nil {
		t.Fatalf("deliver: %v", err)
	}
	waitFor(t, "the send", gated.entered)
	at := h.pendingCopy()
	row := h.store.load(h.token).CopyLease
	gated.release <- struct{}{}
	h.settle(h.m)
	h.m.Wait()
	if !row.Held() || !slices.Contains(row.Copies, at) {
		t.Fatalf("while the send stood at its prompt, the claim's row held the lease %+v, want one covering %s", row, at)
	}
}

// A daemon start reads the lease off the claim's row. Here the lease is of a prompt frame that
// was written and went unanswered, which may still run, so no read mark names it: the restored
// claim holds the copy all the same.
func TestALeaseOfAnUnansweredPromptSurvivesADaemonStart(t *testing.T) {
	t.Parallel()
	var released atomic.Int32
	h, _ := leaseHarness(t, &released)
	gated := newGatedConn()
	h.conns.Register(h.token, gated)
	gated.FailPrompt(unansweredPrompt)
	if err := h.m.Handle(h.ctx, RequestDeliver{Claim: h.token, Task: "implement task a", Phase: phase.Implementing, Generation: 5}); err != nil {
		t.Fatalf("deliver: %v", err)
	}
	waitFor(t, "the send", gated.entered)
	at := h.pendingCopy()
	gated.release <- struct{}{}
	h.settle(h.m)
	h.m.Wait()
	if p := h.pending(); !p.DeliveredAt.IsZero() || !h.m.View().TurnIn(at) {
		t.Fatalf("control: the unanswered prompt left the task %+v and the claim holding %s = %v, want it unread and held", p, at, h.m.View().TurnIn(at))
	}
	h.restart()
	if view := h.m.View(); !view.TurnIn(at) {
		t.Fatalf("the restored claim holds %s = false, want it held by the lease its row keeps: the unanswered prompt may still run", at)
	}
}

// A lease held over a process the claim's row no longer records (a let-go whose stop the daemon
// that made it never confirmed) ends once the runtime reports that process gone: the sweep asks
// the runtime of it (askLeaseOver). Until then it holds.
func TestARestoredLeaseOverAProcessTheRowNoLongerRecordsEndsWhenTheRuntimeFindsItGone(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	before := h.locator()
	before.Incarnation += "-before"
	row := h.store.load(h.token)
	row.CopyLease = CopyLease{Since: h.clock.Now(), Process: before, Copies: []string{leaseOwnCopy}}
	if err := h.store.PutClaim(h.ctx, row); err != nil {
		t.Fatalf("write the row with a lease over the process before: %v", err)
	}
	h.restart()
	if !h.m.View().TurnIn(leaseOwnCopy) {
		t.Fatalf("control: the restored claim holds %s = false, want it held by the lease its row keeps", leaseOwnCopy)
	}
	h.rt.ScriptProbeOf(h.token, fake.ProbeResult{Kind: runtime.Gone})
	h.observe(runtime.Alive)
	if view := h.m.View(); view.TurnIn(leaseOwnCopy) {
		t.Fatalf("the sweep found the lease's process gone, yet the claim holds %s", leaseOwnCopy)
	}
}
