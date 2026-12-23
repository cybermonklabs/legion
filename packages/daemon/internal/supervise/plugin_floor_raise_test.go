package supervise

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The boot's step for a session still on a plugin below the task floor (internal/daemon's
// raisePluginFloors) gives a task of the step the claim owes now, no turn having confirmed it, that
// floor (Machine.RaisePluginFloor), so it waits for a process on a plugin that meets the floor
// rather than going to the older plugin.

// olderDaemonsTask is the task a daemon before this one queued for the claim.
const olderDaemonsTask = "work the daemon before this one queued"

// heldOlderTask is h's claim as this daemon restores it from the record of a daemon before it that
// queued it a phase task, olderDaemonsTask, unsent and unconfirmed, with no floor, shaped by edit:
// the store holds the delivery, and the restart builds the machine from it, on the daemon h's
// machine runs.
func heldOlderTask(t *testing.T, h *harness, edit func(*Delivery)) Delivery {
	t.Helper()
	held := Delivery{ID: "outbox:71", Task: olderDaemonsTask, Phase: phase.Implementing, Generation: 1, QueuedAt: h.clock.Now()}
	if edit != nil {
		edit(&held)
	}
	if err := h.store.PutDelivery(h.ctx, h.token, held); err != nil {
		t.Fatalf("store the task the daemon before queued: %v", err)
	}
	h.deps = h.m.deps
	h.restart()
	if p := h.claim().Pending; p == nil || p.ID != held.ID || p.MinPluginContract != 0 || !p.ConfirmedAt.IsZero() {
		t.Fatalf("the restored claim holds %+v, want the unconfirmed task %s with no floor", p, held.ID)
	}
	return held
}

// wantNoFloor fails t unless h's claim still holds held with no floor, in memory and in the store.
func wantNoFloor(t *testing.T, h *harness, held Delivery) {
	t.Helper()
	if p := h.pending(); p.ID != held.ID || p.MinPluginContract != 0 {
		t.Fatalf("the claim holds %+v, want %s with no floor", p, held.ID)
	}
	if stored, found := h.store.delivery(h.token); !found || stored.ID != held.ID || stored.MinPluginContract != 0 {
		t.Fatalf("the store holds the delivery %+v (found %t), want %s with no floor", stored, found, held.ID)
	}
}

// A ready claim whose session registered below the floor, holding a phase task no turn has
// confirmed that carries no floor, has that delivery given the floor: in memory and in the store,
// still unconfirmed, and not sent to the older plugin, which is served a task with no floor
// (TestAMarkedTaskIsNeverSentToAnOlderPluginNoRelaunchCanMove).
func TestRaisePluginFloorGivesAnOlderPluginsHeldTaskTheFloor(t *testing.T) {
	t.Parallel()
	h := floorHarness(t)
	held := heldOlderTask(t, h, nil)

	if err := h.m.RaisePluginFloor(h.ctx, floorContract, held.ID); err != nil {
		t.Fatalf("raise the plugin floor: %v", err)
	}

	if p := h.pending(); p.ID != held.ID || p.Task != held.Task || p.MinPluginContract != floorContract || !p.ConfirmedAt.IsZero() || p.Prompted {
		t.Fatalf("the claim holds %+v, want %s unsent and unconfirmed at floor %d", p, held.ID, floorContract)
	}
	h.wantPrompts(0)
	h.wantState(StateReady)
	if stored, found := h.store.delivery(h.token); !found || stored.ID != held.ID || stored.MinPluginContract != floorContract {
		t.Fatalf("the store holds the delivery %+v (found %t), want %s at floor %d", stored, found, held.ID, floorContract)
	}
}

// RaisePluginFloor waits for the machine's lock only as long as its context lets it. A decision of
// the machine holds the lock (as a launch try does, for up to a try's bound); a raise whose context
// ends meanwhile returns that context's error well before the lock frees, raises nothing, and
// leaves the lock free once the decision lets it go: the waiter it gave up on takes it and lets
// it go at once. The boot's floor pass calls it under its call bound, so the pass ends within its
// own bound whatever a machine is doing.
//
// Its control (prs2-plant-raise-plain-lock.patch): the plain Lock, under which the raise waits for
// the decision and does not return within the bound.
func TestRaisePluginFloorGivesUpTheLockWithItsContext(t *testing.T) {
	t.Parallel()
	h := floorHarness(t)
	held := heldOlderTask(t, h, nil)
	h.m.mu.Lock()
	var release sync.Once
	unlock := func() { release.Do(h.m.mu.Unlock) }
	defer unlock()
	ctx, cancel := context.WithTimeout(h.ctx, 100*time.Millisecond)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- h.m.RaisePluginFloor(ctx, floorContract, held.ID) }()

	err := testwait.ReceiveWithin(t, 20*time.Second, "the raise's return while a decision holds the lock",
		"it waited for the machine's lock past its context", done)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the raise under a held lock returned %v, want its context's deadline", err)
	}
	unlock()
	testwait.Eventually(t, "the machine's lock to be free once the decision lets it go", func() bool {
		if !h.m.mu.TryLock() {
			return false
		}
		h.m.mu.Unlock()
		return true
	})
	wantNoFloor(t, h, held)
}

// RaisePluginFloor leaves a claim as it is where its session registered at or above the floor,
// where its task is confirmed, where it holds no task, and where the task it holds is no task of
// the step it owes now: an operator's task of no phase, a task of news alone, a delivery other
// than the one the boot read, and a task whose step no longer stands.
func TestRaisePluginFloorLeavesAClaimItDoesNotCover(t *testing.T) {
	t.Parallel()
	t.Run("registered at the floor", func(t *testing.T) {
		t.Parallel()
		h := updateHarness(t, floorContract)
		h.reach(StateReady)
		held := heldOlderTask(t, h, nil)

		if err := h.m.RaisePluginFloor(h.ctx, floorContract, held.ID); err != nil {
			t.Fatalf("raise the plugin floor: %v", err)
		}

		wantNoFloor(t, h, held)
	})
	t.Run("a confirmed task", func(t *testing.T) {
		t.Parallel()
		h := floorHarness(t)
		h.reach(StateWorking)
		confirmed := h.pending()
		if confirmed.ConfirmedAt.IsZero() {
			t.Fatalf("the working claim holds %+v, want its task confirmed", confirmed)
		}

		if err := h.m.RaisePluginFloor(h.ctx, floorContract, confirmed.ID); err != nil {
			t.Fatalf("raise the plugin floor: %v", err)
		}

		if p := h.pending(); p.ID != confirmed.ID || p.MinPluginContract != 0 || p.ConfirmedAt.IsZero() {
			t.Fatalf("the claim holds %+v, want its confirmed task %s with no floor", p, confirmed.ID)
		}
		if stored, found := h.store.delivery(h.token); !found || stored.MinPluginContract != 0 {
			t.Fatalf("the store holds the delivery %+v (found %t), want it with no floor", stored, found)
		}
	})
	t.Run("no task", func(t *testing.T) {
		t.Parallel()
		h := floorHarness(t)

		if err := h.m.RaisePluginFloor(h.ctx, floorContract, "outbox:71"); err != nil {
			t.Fatalf("raise the plugin floor: %v", err)
		}

		if p := h.claim().Pending; p != nil {
			t.Fatalf("the claim holds %+v, want no task", p)
		}
		if stored, found := h.store.delivery(h.token); found {
			t.Fatalf("the store holds the delivery %+v, want none", stored)
		}
	})
	for _, tc := range []struct {
		name string
		edit func(*Delivery)
		id   string
		gone bool
	}{
		{name: "an operator's task of no phase", edit: func(d *Delivery) { d.Phase, d.Generation = "", 0 }},
		{name: "a task of news alone", edit: func(d *Delivery) { d.NewsOnly = true }},
		{name: "another delivery than the boot read", id: "outbox:70"},
		{name: "a task whose step no longer stands", gone: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := floorHarness(t)
			held := heldOlderTask(t, h, tc.edit)
			if tc.gone {
				// Set after the restore, so the restart's own send does not drop the task first.
				h.m.deps.StepStands = func(context.Context, Claim, Delivery) (bool, error) { return false, nil }
			}
			id := held.ID
			if tc.id != "" {
				id = tc.id
			}

			if err := h.m.RaisePluginFloor(h.ctx, floorContract, id); err != nil {
				t.Fatalf("raise the plugin floor: %v", err)
			}

			wantNoFloor(t, h, held)
		})
	}
}
