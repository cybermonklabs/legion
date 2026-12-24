package daemon

import (
	"context"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

type projectRelease struct {
	marked       atomic.Bool
	hook         atomic.Pointer[releaseAskHook]
	finishedActs atomic.Bool
	unmarked     func()
	sweepingOnce sync.Once
	sweeping     chan struct{}
}

func (r *projectRelease) mark() bool {
	return r.marked.CompareAndSwap(false, true)
}

func (r *projectRelease) recorded(hook releaseAskHook) {
	r.hook.Store(&hook)
}

type releaseAskHook struct {
	id       int64
	bound    time.Time
	clockNow func() time.Time
	reached  func(claim.Token)
}

func (r *projectRelease) recordedHook() *releaseAskHook {
	if r == nil {
		return nil
	}
	return r.hook.Load()
}

func (r *projectRelease) runningHook() *releaseAskHook {
	if r.finished() || !r.held() {
		return nil
	}
	return r.recordedHook()
}

func (r *projectRelease) finish() {
	r.finishedActs.Store(true)
}

func (r *projectRelease) finished() bool {
	return r != nil && r.finishedActs.Load()
}

func (r *projectRelease) unmark() {
	r.hook.Store(nil)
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

func (r *projectRelease) ownRound() string {
	hook := r.recordedHook()
	if hook == nil || !r.held() {
		return ""
	}
	return projectReleaseRound(hook.id)
}

func (r *projectRelease) askRound() string {
	if hook := r.runningHook(); hook != nil {
		return projectReleaseRound(hook.id)
	}
	return ""
}

const projectReleaseRoundPrefix = "release:"

func projectReleaseRound(id int64) string {
	return projectReleaseRoundPrefix + strconv.FormatInt(id, 10)
}

var errProjectReleased = wait.Routine(wait.New(api.ProjectReleaseHeldSentence))
