package supervise

import (
	"errors"
	"testing"
)

func TestADeliveryOverwriteCannotProveAnEarlierCombinedReset(t *testing.T) {
	h, s, first, second := ownershipWorkingResults(t)
	first.Error, first.HTTPStatus = "overloaded", 529
	s.full = func(Claim, Delivery) error { return checkRefusal() }
	if err := h.handle(first); err == nil || s.reads != 1 {
		t.Fatalf("setup: A's provider checkpoint was not refused and rebuilt: reads=%d err=%v", s.reads, err)
	}
	h.advance(testProbe)
	attempted := 0
	s.full = func(c Claim, d Delivery) error {
		if c.ProviderErrorRun == 0 && !d.ConfirmedAt.IsZero() {
			attempted++
		}
		return errBoom
	}
	if err := h.handle(second); !errors.Is(err, errBoom) || attempted == 0 {
		t.Fatalf("setup: B did not attempt its uncommitted combined reset: attempts=%d err=%v", attempted, err)
	}
	h.m.mu.Lock()
	d := *h.m.claim.Pending
	d.ConfirmedAt = h.store.load(h.token).Pending.ConfirmedAt
	d.Ran = false
	err := h.m.putDelivery(h.ctx, d)
	h.m.unlock()
	if err != nil {
		t.Fatalf("setup: later delivery-only overwrite failed: %v", err)
	}
	c := h.store.load(h.token)
	if c.ProviderErrorRun != 0 || c.Pending == nil || !c.Pending.ConfirmedAt.IsZero() || c.Pending.Ran {
		t.Fatalf("setup: the overwrite changed the claim or stored B's confirmation: %+v", c)
	}
	s.full = func(Claim, Delivery) error { return checkRefusal() }
	s.read = func() (bool, error) { return false, errBoom }
	if err := h.handle(h.sweepEvent()); err == nil || h.m.rereadOwed == "" {
		t.Fatalf("setup: repair did not leave unread recovery: %v", err)
	}
	h.must(first)
	s.full, s.read = nil, nil
	h.advance(2 * testProbe)
	c = h.store.load(h.token)
	if c.ProviderErrorRun != 1 || c.Pending == nil || c.Pending.ProviderErrorRetries != 1 {
		t.Fatalf("delivery overwrite retroactively proved the combined reset: run=%d pending=%+v, want run/retries 1/1", c.ProviderErrorRun, c.Pending)
	}
}
