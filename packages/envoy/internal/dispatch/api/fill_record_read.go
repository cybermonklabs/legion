package api

import (
	"context"
	"log/slog"
	"sync/atomic"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
)

const fillRecordReread = time.Second

const fillRecordReadBound = 10 * time.Second

type fillRecordRead struct {
	filled   atomic.Bool
	rereadAt atomic.Int64
	reads    singleflight.Group
}

func (r *fillRecordRead) done(ctx context.Context, c clock.Clock, read func(context.Context) (bool, error), warning string) bool {
	if _, atCut := asof.CutFrom(ctx); atCut {
		return false
	}
	if r.filled.Load() {
		return true
	}
	if c.Now().UnixNano() < r.rereadAt.Load() {
		return false
	}
	answer := r.reads.DoChan("", func() (any, error) {
		if r.filled.Load() {
			return true, nil
		}
		now := c.Now().UnixNano()
		if now < r.rereadAt.Load() {
			return false, nil
		}
		readCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), fillRecordReadBound)
		defer cancel()
		done, err := read(readCtx)
		switch {
		case err != nil:
			if ctx.Err() == nil {
				slog.Warn(warning, "error", err)
			}
			r.rereadAt.Store(now + int64(fillRecordReread))
			return false, nil
		case done:
			r.filled.Store(true)
		default:
			r.rereadAt.Store(now + int64(fillRecordReread))
		}
		return done, nil
	})
	select {
	case result := <-answer:
		return result.Val.(bool)
	case <-ctx.Done():
		return false
	}
}
