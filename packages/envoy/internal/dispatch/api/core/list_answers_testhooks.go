//go:build testhooks

package core

import "sync/atomic"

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
