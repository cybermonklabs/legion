package core

import (
	"context"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/connwait"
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
	reads    connwait.Group
}

func (r *fillRecordRead) State(ctx context.Context, c clock.Clock, read func(context.Context) (bool, error), warning string) FillState {
	if last, held := r.held(c); held {
		return last
	}
	answer, joined, leave := r.reads.DoChan(ctx, "", func(shared context.Context) (any, error) {
		if last, held := r.held(c); held {
			return last, nil
		}
		reread := c.Now().Add(fillRecordReread).UnixNano()
		readCtx, cancel := context.WithTimeout(shared, FillRecordReadBound)
		defer cancel()
		done, err := read(readCtx)
		if refused := connwait.EndedOnRefusal(readCtx); err != nil && refused != nil {
			return FillUnread, refused
		}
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
	defer leave()
	select {
	case result := <-answer:
		return result.Val.(FillState)
	case <-joined.Done():
		return FillUnread
	}
}

func (r *fillRecordRead) held(c clock.Clock) (last FillState, held bool) {
	held = c.Now().UnixNano() < r.rereadAt.Load()
	last = FillState(r.last.Load())
	return last, held || last == FillDone
}
