package supervise

import (
	"slices"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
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
	if p := h.pending(); !p.DeliveredAt.IsZero() || !h.m.View().holds(at) {
		t.Fatalf("control: the unanswered prompt left the task %+v and the claim holding %s = %v, want it unread and held", p, at, h.m.View().holds(at))
	}
	h.restart()
	if view := h.m.View(); !view.holds(at) {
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
	if !h.m.View().holds(leaseOwnCopy) {
		t.Fatalf("control: the restored claim holds %s = false, want it held by the lease its row keeps", leaseOwnCopy)
	}
	h.rt.ScriptProbeOf(h.token, fake.ProbeResult{Kind: runtime.Gone})
	h.observe(runtime.Alive)
	if view := h.m.View(); view.holds(leaseOwnCopy) {
		t.Fatalf("the sweep found the lease's process gone, yet the claim holds %s", leaseOwnCopy)
	}
}

func TestACloneSlotWaitDoesNotExtendAnEarlierCopyLease(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	const nextCopy = "legion/LEGION-209.next"
	previous := h.locator()
	previous.Incarnation += "-before"
	row := h.store.load(h.token)
	row.CopyLease = CopyLease{Since: h.clock.Now(), Process: previous, Copies: []string{leaseOwnCopy}}
	if err := h.store.PutClaim(h.ctx, row); err != nil {
		t.Fatalf("write the earlier process's lease: %v", err)
	}
	implementerIdentity(h)
	var takes atomic.Int32
	h.deps.TakeAdoption = func(AdoptionCopy) (claim.Token, bool) {
		takes.Add(1)
		return testerToken, false
	}
	h.restart()
	h.must(RequestDeliver{Claim: h.token, Task: "implement the next task", Phase: phase.Implementing, Generation: 5, Branch: nextCopy})
	h.m.Wait()
	view := h.m.View()
	if takes.Load() != 1 || view.Pending == nil || view.Pending.Prompted || !view.holds(leaseOwnCopy) {
		t.Fatalf("control: %d clone slot attempts, pending=%+v and lease=%+v; want one refused take, no prompt and the earlier copy held",
			takes.Load(), view.Pending, view.CopyLease)
	}
	if view.holds(nextCopy) {
		t.Fatalf("the clone's slot refused the send, yet its lease now holds %s", nextCopy)
	}
}

// The first start of this release reads rows an earlier release wrote, whose copy_lease is the
// migration's default, no lease. A claim in a turn there still holds where its agent may be: the
// build starts its lease (buildOver). The control: a row this release wrote keeps its own lease.
func TestAClaimInATurnOnARowAnEarlierReleaseWroteHoldsItsCopy(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		earlier bool
	}{
		{"control: the row this release wrote", false},
		{"the row an earlier release wrote", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			h.reach(StateWorking)
			row := h.store.load(h.token)
			if !row.CopyLease.Held() {
				t.Fatalf("control: the row of a claim in its turn holds no lease: %+v", row.CopyLease)
			}
			if tc.earlier {
				row.CopyLease = CopyLease{}
				if err := h.store.PutClaim(h.ctx, row); err != nil {
					t.Fatalf("write the row as an earlier release wrote it: %v", err)
				}
			}
			h.restart()
			if v := h.m.View(); v.State != StateWorking || !v.holds(leaseOwnCopy) {
				t.Fatalf("the claim restored in its turn is %s and holds %s = %v, want it working and held: its turn runs there",
					v.State, leaseOwnCopy, v.holds(leaseOwnCopy))
			}
		})
	}
}

func TestARestartDoesNotKeepTheCopyLeaseOfARecordedEndedProcess(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		dropLease   bool
		replacedEnd bool
		wantHold    bool
		streaming   bool
	}{
		{name: "existing lease and a turn still running", streaming: true},
		{name: "row from a daemon without leases and a turn still running", dropLease: true, streaming: true},
		{name: "the process is alive but the turn is over"},
		{name: "end belongs to a replaced process", replacedEnd: true, wantHold: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			h.reach(StateWorking)
			row := h.store.load(h.token)
			if row.Locator == nil || !row.CopyLease.Held() {
				t.Fatalf("the original turn had no recorded process and lease: %+v", row.CopyLease)
			}
			row.ProcessEnded = EndedProcess{At: h.clock.Now(), Generation: row.Generation, Incarnation: row.Locator.Incarnation}
			if tc.dropLease {
				row.CopyLease = CopyLease{}
			}
			if tc.replacedEnd {
				row.ProcessEnded.Incarnation = "previous-process"
			}
			if err := h.store.PutClaim(h.ctx, row); err != nil {
				t.Fatal(err)
			}
			h.restart()
			if v := h.m.View(); v.holds(leaseOwnCopy) != tc.wantHold {
				t.Fatalf("the restored copy lease is %+v, want a hold on %s: %v", v.CopyLease, leaseOwnCopy, tc.wantHold)
			}
			if !tc.replacedEnd {
				h.conn.SetStreaming(tc.streaming)
				h.observe(runtime.Alive)
				if v := h.m.View(); !v.ProcessEndedAt().IsZero() || v.holds(leaseOwnCopy) != tc.streaming {
					t.Fatalf("after the running verdict: end=%s, lease=%+v; want a hold: %v", v.ProcessEndedAt(), v.CopyLease, tc.streaming)
				}
			}
		})
	}
}

func TestARecordedEndOverturnedAfterRestartKeepsTheTakenPromptsCopy(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		oldMark  bool
		wantHold bool
	}{
		{name: "the restored process took the prompt", wantHold: true},
		{name: "a replaced process took the prompt", oldMark: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			at := h.takePrompt()
			row := h.store.load(h.token)
			if row.Locator == nil || row.Pending == nil || row.Pending.MarkedIn != row.Locator.Incarnation ||
				row.Pending.DeliveredAt.IsZero() || !row.Pending.ConfirmedAt.IsZero() || !row.CopyLease.Held() {
				t.Fatalf("want the stored process's accepted prompt before its turn starts: %+v", row.Pending)
			}
			row.ProcessEnded = EndedProcess{At: h.clock.Now(), Generation: row.Generation, Incarnation: row.Locator.Incarnation}
			if tc.oldMark {
				row.Pending.MarkedIn = "previous-process"
			}
			if err := h.store.PutClaimAndDelivery(h.ctx, row, *row.Pending); err != nil {
				t.Fatal(err)
			}
			h.restart()
			h.conns.Remove(h.token)
			if v := h.m.View(); v.holds(at) {
				t.Fatalf("the ended process held %s at restart: %+v", at, v.CopyLease)
			}
			h.observe(runtime.Alive)
			if v := h.m.View(); !v.ProcessEndedAt().IsZero() || v.holds(at) != tc.wantHold {
				t.Fatalf("after the running verdict without a connection: end=%s, lease=%+v; want a hold on %s: %v",
					v.ProcessEndedAt(), v.CopyLease, at, tc.wantHold)
			}
		})
	}
}

// A lease a daemon start read back over a process the row no longer records also covers what the
// process the row records added to it: here a prompt that process acknowledged, whose turn may
// still start. The runtime's report that the earlier process is gone ends that process's part
// alone, so the lease stays over the process the row records while its prompt is open. The
// control: a lease over the process the row records, which the sweep asks the runtime nothing of,
// stays held by the open prompt.
func TestAnEarlierProcessesStopKeepsTheCurrentProcessesPromptHeld(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		old  bool
	}{
		{"control: the lease over the process the row records", false},
		{"the lease over a process the row no longer records", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			h.reach(StateReady)
			over := h.locator()
			if tc.old {
				over.Incarnation += "-before"
			}
			row := h.store.load(h.token)
			row.CopyLease = CopyLease{Since: h.clock.Now(), Process: over, Copies: []string{leaseOwnCopy}}
			if err := h.store.PutClaim(h.ctx, row); err != nil {
				t.Fatalf("write the row's lease: %v", err)
			}
			h.restart()
			h.must(RequestDeliver{Claim: h.token, Task: "read the record and go on"})
			h.settle(h.m)
			p := h.claim().Pending
			if v := h.m.View(); v.State != StateReady || !v.holds(leaseOwnCopy) || p == nil || p.DeliveredAt.IsZero() {
				t.Fatalf("control: want the claim ready with an acknowledged prompt and %s held; state %s, held %v, pending %+v",
					leaseOwnCopy, v.State, v.holds(leaseOwnCopy), p)
			}
			h.rt.ScriptProbeOf(h.token, fake.ProbeResult{Kind: runtime.Gone})
			h.observe(runtime.Alive)
			v := h.m.View()
			if v.State != StateReady {
				t.Fatalf("control: after the sweep the claim is %s, want ready", v.State)
			}
			if !v.holds(leaseOwnCopy) {
				t.Fatalf("the agent of the process the row records acknowledged a prompt whose turn has not started, yet once the runtime reported a process gone the claim holds %s = false (lease %+v)",
					leaseOwnCopy, v.CopyLease)
			}
		})
	}
}
