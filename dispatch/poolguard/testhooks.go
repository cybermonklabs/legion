//go:build testhooks

package poolguard

import (
	"context"
	"sync/atomic"
)

type xidWindowMark struct {
	written atomic.Bool
}

func (m *xidWindowMark) clear() { m.written.Store(false) }

func InXidWindow(ctx context.Context) bool {
	state, ok := ctx.Value(holdingKey{}).(*holding)
	return ok && state.connection.Load() && state.wrote.written.Load()
}

func OpenXidWindow(ctx context.Context) bool {
	state, ok := ctx.Value(holdingKey{}).(*holding)
	if !ok || !state.connection.Load() {
		return false
	}
	state.wrote.written.Store(true)
	return true
}
