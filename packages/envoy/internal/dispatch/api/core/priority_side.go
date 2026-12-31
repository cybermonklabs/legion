package core

import (
	"context"

	"log/slog"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/clock"
)

const priorityShareReread = time.Minute

type PrioritySide int

type PriorityShares struct {
	None   float64           `json:"-" dispatch:"private"`
	Levels map[int16]float64 `json:"-" dispatch:"private"`
}

type priorityShareRead struct {
	shares   atomic.Pointer[PriorityShares]
	rereadAt atomic.Int64
}

func (r *priorityShareRead) Current(ctx context.Context, c clock.Clock, read func(context.Context) (*PriorityShares, error)) *PriorityShares {
	now := c.Now().UnixNano()
	if at := r.rereadAt.Load(); now >= at && r.rereadAt.CompareAndSwap(at, now+int64(priorityShareReread)) {
		shares, err := read(ctx)
		switch {
		case err == nil:
			r.shares.Store(shares)
		case ctx.Err() == nil:
			slog.Warn("dispatch: read the planner's statistics of issue_resolved's priorities; a stored priority= read keeps the side it read before", "error", err)
		}
	}
	return r.shares.Load()
}
