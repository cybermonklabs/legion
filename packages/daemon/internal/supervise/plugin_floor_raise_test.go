package supervise

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

const olderDaemonsTask = "work the daemon before this one queued"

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

func wantNoFloor(t *testing.T, h *harness, held Delivery) {
	t.Helper()
	if p := h.pending(); p.ID != held.ID || p.MinPluginContract != 0 {
		t.Fatalf("the claim holds %+v, want %s with no floor", p, held.ID)
	}
	if stored, found := h.store.delivery(h.token); !found || stored.ID != held.ID || stored.MinPluginContract != 0 {
		t.Fatalf("the store holds the delivery %+v (found %t), want %s with no floor", stored, found, held.ID)
	}
}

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
