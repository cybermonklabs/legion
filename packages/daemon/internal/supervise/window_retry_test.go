package supervise

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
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
		h.deps.LookHolds = func(context.Context, string, claim.Role, CheckLook, string) (bool, error) {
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

// A fresh session asked in the window after a refused claim write is done when asked: the agent is
// stopped, its session left behind, and the claim admitted and written launching with no process,
// all at once, so a restart would relaunch it. The new agent's launch is made at the window's end,
// once, when the machine makes claim writes again.
func TestAFreshSessionInTheWindowLaunchesAtItsEnd(t *testing.T) {
	t.Parallel()
	h, s := refusingHarness(t, queuedClaim())
	h.reach(StateReady)
	until := h.clock.Now().Add(testProbe)
	s.refuseCalls("PutClaim")
	c := h.claim()
	if err := h.m.EntryGiven(h.ctx, c.Role, c.GivenEntry+1); !errors.Is(err, s.err) {
		t.Fatalf("the write that opens the window answered %v, want the store's refusal", err)
	}
	h.settle(h.m)
	s.refuseWhere(nil)
	stops, starts := len(h.calls("Stop")), h.starts(testToken)

	if err := h.handle(RequestFreshSession{Claim: testToken, By: AskedByOperator}); err != nil {
		t.Fatalf("the fresh session inside the window answered %v, want it taken", err)
	}
	got, stored := h.claim(), h.store.load(testToken)
	if got.State != StateLaunching || got.Locator != nil || got.Session != "" || len(h.calls("Stop")) != stops+1 {
		t.Fatalf("after the fresh session inside the window the claim is %s with process %+v and session %q, %d stops; want it launching with no process and no session, its agent stopped once",
			got.State, got.Locator, got.Session, len(h.calls("Stop"))-stops)
	}
	if stored.State != StateLaunching || stored.Locator != nil || stored.Session != "" {
		t.Fatalf("after the fresh session inside the window the row is %s with process %+v and session %q; want it written launching with no process and no session",
			stored.State, stored.Locator, stored.Session)
	}
	h.advance(until.Sub(h.clock.Now()) - time.Second)
	if n := h.starts(testToken) - starts; n != 0 {
		t.Fatalf("%d processes started inside the window, want none", n)
	}
	h.advance(time.Second)
	if n := h.starts(testToken) - starts; n != 1 {
		t.Fatalf("at the window's end the fresh session started %d processes, want its one launch", n)
	}
	h.advance(testProbe)
	if n := h.starts(testToken) - starts; n != 1 {
		t.Fatalf("a probe interval after the window %d processes started, want the one launch alone", n)
	}
}

// Retiring a task while the boot's relaunch waits keeps that relaunch owed, in memory and in the
// store, with its retry armed, and the relaunch is made once.
func TestARetirementWhileTheBootsRelaunchWaitsKeepsItOwed(t *testing.T) {
	t.Parallel()
	for _, look := range []bool{false, true} {
		t.Run(fmt.Sprintf("look=%t", look), func(t *testing.T) {
			lookHolds := true
			c := queuedClaim()
			c.State, c.Generation = StateLaunching, 1
			c.LaunchFrom = AutomaticLaunch()
			c.Pending = &Delivery{ID: "outbox:58", Task: "old task", Phase: phase.Testing, Generation: 1, QueuedAt: epoch}
			if look {
				c.Pending.CheckLook = CheckLook{Look: 1, OpenedAt: epoch}
				c.Pending.LookID = "look-1"
			}
			h, _ := refusingHarness(t, c, func(h *harness) {
				h.deps.LookHolds = func(context.Context, string, claim.Role, CheckLook, string) (bool, error) {
					return lookHolds, nil
				}
			})
			if err := h.store.PutDelivery(h.ctx, testToken, *c.Pending); err != nil {
				t.Fatal(err)
			}
			if ok, err := h.m.ReleaseUnfinishedLaunch(h.ctx); !ok || err != nil {
				t.Fatalf("release unfinished launch: %t, %v", ok, err)
			}
			h.store.fail("AdmitClaim", context.DeadlineExceeded)
			if err := h.handle(spawnUnfinished); err == nil {
				t.Fatal("boot relaunch with unanswered admission returned no error")
			}
			h.store.fail("AdmitClaim", nil)
			lookHolds = false
			var retired bool
			var err error
			if look {
				retired, err = h.m.RetireLookTask(h.ctx, c.Pending.CheckLook, false)
			} else {
				retired, err = h.m.RetireStoppedTask(h.ctx, phase.Testing, 1, 0)
			}
			if !retired || err != nil {
				t.Fatalf("retiring task: %t, %v", retired, err)
			}
			stored := h.store.load(testToken)
			if stored.State != StateQueued || stored.Pending != nil {
				t.Fatalf("stored claim after retirement = %s, task %+v; want queued and no task", stored.State, stored.Pending)
			}
			// The boot's relaunch waits as its mark in the store (Claim.OwedBootRelaunch), the claim
			// queued in memory as in the store and its retry armed.
			if got := h.claim(); !got.OwedBootRelaunch() || got.Locator != nil || !stored.OwedBootRelaunch() || !h.armed(TimerBootRelaunch) {
				t.Fatalf("live claim after retirement = %s (relaunch owed %t, stored %t), process %+v, retry armed %t; want the boot's relaunch owed in both and its retry armed",
					got.State, got.OwedBootRelaunch(), stored.OwedBootRelaunch(), got.Locator, h.armed(TimerBootRelaunch))
			}
			h.advance(testProbe)
			h.wantStarts(testToken, 1)
		})
	}
}
