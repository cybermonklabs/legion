//go:build testhooks

package core

import (
	"container/list"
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

type listReadsTestHooks struct {
	listKeeps   sync.Mutex
	listForgets uint64
}

func (h *listReadsTestHooks) BeginListRead() ListReadBegun {
	h.listKeeps.Lock()
	defer h.listKeeps.Unlock()
	return ListReadBegun{forgets: h.listForgets}
}

// AroundListKeep runs keep unless the server forgot its lists after the read began: after a test
// restore, the same basis can come again with other rows behind it.
func (h *listReadsTestHooks) AroundListKeep(begun ListReadBegun, keep func()) {
	h.listKeeps.Lock()
	defer h.listKeeps.Unlock()
	if begun.forgets == h.listForgets {
		keep()
	}
}

// forgetLists drops each comment list and each list answer that the server keeps.
func (s *Server) forgetLists() {
	s.Hooks.listKeeps.Lock()
	defer s.Hooks.listKeeps.Unlock()
	s.Hooks.listForgets++
	if s.ListAnswers != nil {
		s.ListAnswers.DeleteFunc(func(ListAnswerKey) bool { return true })
	}
	if lists := s.CommentLists; lists != nil {
		lists.mu.Lock()
		defer lists.mu.Unlock()
		lists.Items, lists.Order = map[CommentListKey]*list.Element{}, list.New()
		lists.held, lists.evicted = 0, 0
	}
}
