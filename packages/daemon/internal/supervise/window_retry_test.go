package supervise

import (
	"context"
	"errors"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/wait"
)

// A boot launch whose work its issue left is not revived by an unanswered final look read. The
// boot's relaunch of a launch it released meets the window after a refused claim write, so it
// waits for the window's end as the boot's own retry (armBootRelaunch). The issue leaves the
// start's work meanwhile, so the retry at the window's end judges the start left
// (startLeftWhileParked), as the launch gate judges it (admitTry), and ends the claim's session at
// once with no process (startLeft): the check look task the claim holds is not read to keep the
// launch, so the read of that look after the window-end decision's own settle, which fails, decides
// nothing about it. The claim is queued, no boot relaunch is owed in memory or in the store, no
// retry is armed, and no process ever starts.
//
// The negative controls are a let-go that keeps the mark (letGo), under which the store still owes
// the boot's relaunch of work its issue left, so the next boot would relaunch it; and the held
// task read again to keep the launch where the start's work left (startLeftWhileParked going on
// where pendingWorkHolds answers), under which the failed read leaves the launch waiting launching
// for the machine's retry.
func TestWindowBootStartLeftSurvivesAFailedFinalLookRead(t *testing.T) {
	t.Parallel()
	holds := true
	// reads counts the reads of the look. failAt, once set, is the first read that fails: the read
	// after the window-end decision's own settle, which holds.
	reads, failAt := 0, 0
	c := queuedClaim()
	c.State, c.Generation, c.Start = StateLaunching, 1, startOfPhase
	c.LaunchFrom = WorkflowLaunch(7)
	c.Pending = &Delivery{ID: "outbox:56", Task: "check", CheckLook: CheckLook{Look: 1, OpenedAt: epoch}, LookID: "look-1", QueuedAt: epoch}
	h, s := refusingHarness(t, c, func(h *harness) {
		stepStandsAnswering(&holds, nil)(&h.deps)
		h.deps.LookHolds = func(context.Context, string, CheckLook, string) (bool, error) {
			reads++
			if failAt > 0 && reads >= failAt {
				return false, context.DeadlineExceeded
			}
			return true, nil
		}
	})
	if err := h.store.PutDelivery(h.ctx, testToken, *c.Pending); err != nil {
		t.Fatal(err)
	}
	if ok, err := h.m.ReleaseUnfinishedLaunch(h.ctx); err != nil || !ok {
		t.Fatalf("release unfinished launch: %t, %v", ok, err)
	}
	until := h.clock.Now().Add(testProbe)
	s.refuseCalls("PutClaim")
	if err := h.m.Retree(h.ctx, "LEGION-300"); !errors.Is(err, s.err) {
		t.Fatalf("opening the window: %v", err)
	}
	s.refuseWhere(nil)
	if err := h.handle(spawnUnfinished); !errors.Is(err, wait.ErrWaiting) {
		t.Fatalf("boot relaunch in window answered %v, want the window's wait", err)
	}
	holds, failAt = false, reads+2
	h.advance(until.Sub(h.clock.Now()))
	if reads < failAt {
		t.Fatalf("look read %d times, want the final read after the window-end decision's settle (read %d), which fails", reads, failAt)
	}
	h.wantStarts(testToken, 0)
	got, stored := h.claim(), h.store.load(testToken)
	if got.State != StateQueued || got.Locator != nil || h.m.BootRelaunchOwed() || stored.OwedBootRelaunch() || !stored.RelaunchOwedAt.IsZero() {
		t.Fatalf("at the window's end the claim is %s with process %+v, boot relaunch owed %t; the store holds %s with relaunch owed at %v; want it queued with no process and no boot relaunch owed in either",
			got.State, got.Locator, h.m.BootRelaunchOwed(), stored.State, stored.RelaunchOwedAt)
	}
	if h.armed(TimerRelaunch) || h.armed(TimerBootRelaunch) {
		t.Fatalf("at the window's end the machine's retry is armed %t and the boot's %t; want neither", h.armed(TimerRelaunch), h.armed(TimerBootRelaunch))
	}
	failAt = 0
	h.advance(testProbe)
	h.wantStarts(testToken, 0)
}
