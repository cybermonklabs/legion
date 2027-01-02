//go:build testhooks

package workkit

import "sync/atomic"

// rosterCacheHooks counts the reads that wait for a fetch or a store of the roster.
type rosterCacheHooks struct {
	Waiting atomic.Int32 `json:"-" dispatch:"private"`
}

func (h *rosterCacheHooks) BeforeWait() (afterWait func()) {
	h.Waiting.Add(1)
	return func() { h.Waiting.Add(-1) }
}
