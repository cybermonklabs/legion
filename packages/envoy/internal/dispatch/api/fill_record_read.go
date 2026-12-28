package api

import (
	"context"
	"log/slog"
	"sync/atomic"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/sjawhar/envoy/clock"
)

const fillRecordReread = time.Second

const fillRecordReadBound = 10 * time.Second

// fillState is what a read of a fill's record says. fillUnread is a read that failed, so the fill may
// be done.
type fillState int32

const (
	fillNotDone fillState = iota
	fillDone
	fillUnread
)

type fillRecordRead struct {
	last     atomic.Int32
	rereadAt atomic.Int64
	reads    singleflight.Group
}

func (r *fillRecordRead) state(ctx context.Context, c clock.Clock, read func(context.Context) (bool, error), warning string) fillState {
	if last, held := r.held(c); held {
		return last
	}
	answer := r.reads.DoChan("", func() (any, error) {
		if last, held := r.held(c); held {
			return last, nil
		}
		reread := c.Now().Add(fillRecordReread).UnixNano()
		readCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), fillRecordReadBound)
		defer cancel()
		done, err := read(readCtx)
		state := fillNotDone
		switch {
		case err != nil:
			if ctx.Err() == nil {
				slog.Warn(warning, "error", err)
			}
			state = fillUnread
		case done:
			state = fillDone
		}
		r.last.Store(int32(state))
		r.rereadAt.Store(reread)
		return state, nil
	})
	select {
	case result := <-answer:
		return result.Val.(fillState)
	case <-ctx.Done():
		return fillUnread
	}
}

func (r *fillRecordRead) held(c clock.Clock) (last fillState, held bool) {
	held = c.Now().UnixNano() < r.rereadAt.Load()
	last = fillState(r.last.Load())
	return last, held || last == fillDone
}
