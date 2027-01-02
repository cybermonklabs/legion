package supervise

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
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
	if p := h.claim().Pending; p == nil || p.ID != held.ID || !p.ConfirmedAt.IsZero() {
		t.Fatalf("the restored claim holds %+v, want the unconfirmed task %s with no floor", p, held.ID)
	}
	return held
}

func wantNoFloor(t *testing.T, h *harness, held Delivery) {
	t.Helper()
	if p := h.pending(); p.ID != held.ID {
		t.Fatalf("the claim holds %+v, want %s with no floor", p, held.ID)
	}
	if stored, found := h.store.delivery(h.token); !found || stored.ID != held.ID {
		t.Fatalf("the store holds the delivery %+v (found %t), want %s with no floor", stored, found, held.ID)
	}
}
