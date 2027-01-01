//go:build testhooks

package core

import "sync/atomic"

// rosterCacheHooks counts the reads that wait for a fetch or a store of the roster.
type rosterCacheHooks struct {
	waiting atomic.Int32
}

func (h *rosterCacheHooks) BeforeWait() (afterWait func()) {
	h.waiting.Add(1)
	return func() { h.waiting.Add(-1) }
}
