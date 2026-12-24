package api

import (
	"context"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
)

const fillRecordReread = time.Second

type fillRecordRead struct {
	filled   atomic.Bool
	rereadAt atomic.Int64
}

func (r *fillRecordRead) done(ctx context.Context, c clock.Clock, read func(context.Context) (bool, error), warning string) bool {
	if _, atCut := asof.CutFrom(ctx); atCut {
		return false
	}
	if r.filled.Load() {
		return true
	}
	now := c.Now().UnixNano()
	at := r.rereadAt.Load()
	if now < at || !r.rereadAt.CompareAndSwap(at, now+int64(fillRecordReread)) {
		return false
	}
	done, err := read(ctx)
	if err != nil {
		if ctx.Err() == nil {
			slog.Warn(warning, "error", err)
		}
		return false
	}
	if done {
		r.filled.Store(true)
	}
	return done
}
