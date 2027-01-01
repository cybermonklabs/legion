//go:build testhooks

package accesslog

import (
	"sync"
	"sync/atomic"
	"time"
)

type sharesHooks struct {
	observing atomic.Bool
	observe   func(kind, key string, spent time.Duration)
}

// OnChargeForTest hands observe each charge the ledger makes from now on, a charge of 0 included,
// with its kind, key and time, for a test that holds every line a server writes to its charge
// where the line's db_ms, cut to the millisecond and often 0, cannot show it. observe runs under
// the ledger's lock, so it must not call the ledger.
func (s *Shares) OnChargeForTest(observe func(kind, key string, spent time.Duration)) {
	s.mu.Lock()
	s.hooks.observe = observe
	s.hooks.observing.Store(observe != nil)
	s.mu.Unlock()
}

func (h *sharesHooks) beforeCharge(ledger sync.Locker, kind chargeKind, id string, spent time.Duration) {
	if !h.observing.Load() {
		return
	}
	ledger.Lock()
	defer ledger.Unlock()
	if h.observe != nil {
		h.observe(kind.String(), ClipID(id), spent)
	}
}
