package core

import (
	"context"
	"log/slog"
	"sync/atomic"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
)

const fillRecordReread = time.Second

const FillRecordReadBound = 10 * time.Second

type FillState int32

const (
	FillNotDone FillState = iota
	FillDone
	FillUnread
)

type fillRecordRead struct {
	last     atomic.Int32
	rereadAt atomic.Int64
	reads    singleflight.Group
}

func (r *fillRecordRead) State(ctx context.Context, c clock.Clock, read func(context.Context) (bool, error), warning string) FillState {
	if last, held := r.held(c); held {
		return last
	}
	answer := r.reads.DoChan("", func() (any, error) {
		if last, held := r.held(c); held {
			return last, nil
		}
		reread := c.Now().Add(fillRecordReread).UnixNano()
		readCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), FillRecordReadBound)
		defer cancel()
		done, err := read(readCtx)
		state := FillNotDone
		switch {
		case err != nil:
			if ctx.Err() == nil {
				slog.Warn(warning, "error", err)
			}
			state = FillUnread
		case done:
			state = FillDone
		}
		r.last.Store(int32(state))
		r.rereadAt.Store(reread)
		return state, nil
	})
	select {
	case result := <-answer:
		return result.Val.(FillState)
	case <-ctx.Done():
		return FillUnread
	}
}

func (r *fillRecordRead) held(c clock.Clock) (last FillState, held bool) {
	held = c.Now().UnixNano() < r.rereadAt.Load()
	last = FillState(r.last.Load())
	return last, held || last == FillDone
}
