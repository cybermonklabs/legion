package daemon

import (
	"context"
	"sync"
	"sync/atomic"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

type projectRelease struct {
	active       atomic.Bool
	publishMu    sync.Mutex
	finishedActs atomic.Bool
	unmarked     func()
	sweepingOnce sync.Once
	sweeping     chan struct{}
}

func (r *projectRelease) mark() bool {
	if !r.active.CompareAndSwap(false, true) {
		return false
	}
	r.finishedActs.Store(false)
	return true
}

func (r *projectRelease) finish() {
	r.finishedActs.Store(true)
}

func (r *projectRelease) finished() bool {
	return r != nil && r.finishedActs.Load()
}

func (r *projectRelease) unmark() {
	r.active.Store(false)
	if r.unmarked != nil {
		r.unmarked()
	}
}

func (r *projectRelease) held() bool {
	return r != nil && r.active.Load()
}

func (r *projectRelease) sweep(acts func()) {
	if r == nil {
		acts()
		return
	}
	turn := r.sweepTurn()
	turn <- struct{}{}
	defer func() { <-turn }()
	if !r.held() {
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
