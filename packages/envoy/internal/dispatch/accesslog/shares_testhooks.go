//go:build testhooks

package accesslog

import "sync/atomic"

type sharesHooks struct {
	observing atomic.Bool
	observe   func(kind, key string, milliseconds int64)
}

// OnChargeForTest hands observe each charge the ledger makes from now on, a charge of 0 ms
// included, with its kind, key and time, for a test that holds every line a server writes to its
// charge where the line's db_ms alone, often 0, cannot show it. observe runs under the ledger's
// lock, so it must not call the ledger.
func (s *Shares) OnChargeForTest(observe func(kind, key string, milliseconds int64)) {
	s.mu.Lock()
	s.hooks.observe = observe
	s.hooks.observing.Store(observe != nil)
	s.mu.Unlock()
}

func (h *sharesHooks) observed() bool { return h.observing.Load() }

func (h *sharesHooks) chargedLocked(kind chargeKind, key string, milliseconds int64) {
	if h.observe != nil {
		h.observe(kind.String(), key, milliseconds)
	}
}
