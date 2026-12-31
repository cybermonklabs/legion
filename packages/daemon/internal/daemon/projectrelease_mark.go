package daemon

import (
	"context"
	"sync"
	"sync/atomic"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

type projectRelease struct {
	marked       atomic.Bool
	finishedActs atomic.Bool
	unmarked     func()
	sweepingOnce sync.Once
	sweeping     chan struct{}
}

func (r *projectRelease) mark() bool {
	return r.marked.CompareAndSwap(false, true)
}

func (r *projectRelease) finish() {
	r.finishedActs.Store(true)
}

func (r *projectRelease) finished() bool {
	return r != nil && r.finishedActs.Load()
}

func (r *projectRelease) unmark() {
	r.marked.Store(false)
	if r.unmarked != nil {
		r.unmarked()
	}
}

func (r *projectRelease) held() bool {
	return r != nil && r.marked.Load()
}

func (r *projectRelease) sweep(acts func()) {
	if r == nil {
		acts()
		return
	}
	turn := r.sweepTurn()
	turn <- struct{}{}
	defer func() { <-turn }()
	if !r.marked.Load() {
		acts()
	}
}

func (r *projectRelease) awaitSweep(ctx context.Context) error {
	turn := r.sweepTurn()
	select {
	case turn <- struct{}{}:
		<-turn
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (r *projectRelease) sweepTurn() chan struct{} {
	r.sweepingOnce.Do(func() { r.sweeping = make(chan struct{}, 1) })
	return r.sweeping
}

var errProjectReleased = wait.Routine(wait.New(api.ProjectReleaseHeldSentence))
