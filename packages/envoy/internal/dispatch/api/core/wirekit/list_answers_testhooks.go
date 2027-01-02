//go:build testhooks

package wirekit

import (
	"sync"
	"sync/atomic"
)

type listAnswersTestHooks struct {
	writes atomic.Uint64
}

func (h *listAnswersTestHooks) afterKeptAnswer() { h.writes.Add(1) }

func (c *ListAnswerCache) answered() uint64 {
	if c == nil {
		return 0
	}
	return c.hooks.writes.Load()
}

// ListReadBegun says how many times the server had forgotten its kept lists when a read of a list
// began, which is before the read of its basis.
type ListReadBegun struct{ forgets uint64 }

type ListReadsTestHooks struct {
	listKeeps   sync.Mutex
	listForgets uint64
}

func (h *ListReadsTestHooks) BeginListRead() ListReadBegun {
	h.listKeeps.Lock()
	defer h.listKeeps.Unlock()
	return ListReadBegun{forgets: h.listForgets}
}

// AroundListKeep runs keep unless the server forgot its lists after the read began: after a test
// restore, the same basis can come again with other rows behind it.
func (h *ListReadsTestHooks) AroundListKeep(begun ListReadBegun, keep func()) {
	h.listKeeps.Lock()
	defer h.listKeeps.Unlock()
	if begun.forgets == h.listForgets {
		keep()
	}
}

// ForgetLists runs drop, and no read of a list that began before it keeps its answer.
func (h *ListReadsTestHooks) ForgetLists(drop func()) {
	h.listKeeps.Lock()
	defer h.listKeeps.Unlock()
	h.listForgets++
	drop()
}
