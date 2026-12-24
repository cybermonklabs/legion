package supervise

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

type standsStore struct {
	*memStore
	stands func(StartWork) bool
}

func (s *standsStore) AdmitTry(ctx context.Context, token claim.Token) (TryFacts, error) {
	facts, err := s.memStore.AdmitTry(ctx, token)
	if err == nil && facts.Start.Phase != "" {
		facts.StartStands = s.stands(facts.Start)
	}
	return facts, err
}

// A start of other work that reaches a claim whose unfinished launch the boot released with its
// relaunch owed (Claim.OwedBootRelaunch), between the boot's release and the boot's relaunch, must
// not ride on that launch. The boot's relaunch (RequestSpawn.Unfinished) is judged at the stored
// start's work alone (admitTry), so where that work has left, its refusal ends the session and
// retires the later start's task after the later start's row has finished.
//
// The test plays the outbox's two orders. Where the record of row 8 waits (ErrStartBehindLaunch),
// row 8 runs again once the boot's relaunch has settled. Where it is recorded, the boot's relaunch
// lands before the outbox reads the claim's state, so the outbox finds the claim launching and
// delivers row 8's task to it (the race).
//
// The control arm keeps the owed launch's work standing: the boot's relaunch then launches, and
// row 8's task goes to that process, whichever order runs.
func TestAStartOfOtherWorkDoesNotRideOnAnOwedBootRelaunch(t *testing.T) {
	t.Parallel()
	taskB := workWith(func(w *StartWork) { w.PlanTask, w.Fence.Entry = "b", 2 })
	for _, tc := range []struct {
		name    string
		aLeaves bool
	}{
		{name: "the owed launch's work left", aLeaves: true},
		{name: "control: the owed launch's work stands"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var aLeft atomic.Bool
			stands := func(w StartWork) bool { return w.PlanTask != "a" || !aLeft.Load() }
			h := pacedHarness(t, wakeRate, func(d *Deps) {
				d.StepStands = func(_ context.Context, _ Claim, d Delivery) (bool, error) {
					return d.PlanTask != "a" || !aLeft.Load(), nil
				}
			})
			h.must(RequestSpawn{Claim: h.token, From: AutomaticLaunch()})

			c := wakeClaim(secondToken, StateQueued)
			c.State, c.Generation, c.LastStartRow = StateLaunching, 1, 7
			c.LaunchFrom, c.Start = WorkflowLaunch(7), parkedWork
			if _, err := h.store.PutClaim(h.ctx, c); err != nil {
				t.Fatal(err)
			}
			deps := h.deps
			deps.Store = &standsStore{memStore: h.store, stands: stands}
			second, err := NewMachine(h.ctx, deps, c)
			if err != nil {
				t.Fatalf("new machine for %s: %v", c.Token, err)
			}
			if released, err := second.ReleaseUnfinishedLaunch(h.ctx); !released || err != nil {
				t.Fatalf("setup: the boot's release = %t, %v; want released", released, err)
			}
			if got := h.claimOf(second); !got.OwedBootRelaunch() || got.LaunchFrom != WorkflowLaunch(7) || got.Start.PlanTask != "a" {
				t.Fatalf("setup: the released claim is %s owing %t, launch %+v of %+v; want row 7's launch of task a owed",
					got.State, got.OwedBootRelaunch(), got.LaunchFrom, got.Start)
			}

			later := laterTask
			err = second.StartedBy(h.ctx, StartRow{ID: 8, Work: taskB, Task: &later})
			waited := errors.Is(err, ErrStartBehindLaunch)
			if err != nil && !waited {
				t.Fatalf("row 8 answered %v, want it recorded or waiting", err)
			}
			h.mustPostTo(second, RequestSpawn{Claim: secondToken, Unfinished: true})
			if !waited {
				h.mustPostTo(second, later)
			}
			aLeft.Store(tc.aLeaves)
			h.clock.Advance(wakeInterval + wakePart)
			h.settle(second)
			if waited {
				if err := second.StartedBy(h.ctx, StartRow{ID: 8, Work: taskB, Task: &later}); err != nil {
					t.Fatalf("row 8 run again answered %v, want it recorded", err)
				}
				if h.claimOf(second).State == StateQueued {
					h.mustPostTo(second, RequestSpawn{Claim: secondToken, Start: taskB, From: WorkflowLaunch(8)})
				}
				h.mustPostTo(second, later)
				h.clock.Advance(wakeInterval + wakePart)
				h.settle(second)
			}
			got := h.claimOf(second)
			if starts := h.starts(secondToken); starts != 1 || got.Pending == nil || got.Pending.ID != later.ID {
				t.Fatalf("row 8 recorded=%t: the claim is %s over %+v holding %+v after %d starts; want one launch holding row 8's task %s",
					!waited, got.State, got.Locator, got.Pending, starts, later.ID)
			}
		})
	}
}
