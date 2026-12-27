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
	orphans      sweepTurn
	caches       sweepTurn
}

type sweepTurn struct {
	once  sync.Once
	taken chan struct{}
}

func (t *sweepTurn) channel() chan struct{} {
	t.once.Do(func() { t.taken = make(chan struct{}, 1) })
	return t.taken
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
	r.unlessMarked(&r.orphans, acts)
}

func (r *projectRelease) cachePass(acts func()) {
	if r == nil {
		acts()
		return
	}
	r.unlessMarked(&r.caches, acts)
}

func (r *projectRelease) unlessMarked(turn *sweepTurn, acts func()) {
	taken := turn.channel()
	taken <- struct{}{}
	defer func() { <-taken }()
	if !r.marked.Load() {
		acts()
	}
}

func (r *projectRelease) awaitSweeps(ctx context.Context) error {
	for _, turn := range []*sweepTurn{&r.orphans, &r.caches} {
		taken := turn.channel()
		select {
		case taken <- struct{}{}:
			<-taken
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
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

func projectReleaseRound(id int64) string {
	return "release:" + strconv.FormatInt(id, 10)
}

var errProjectReleased = wait.Routine(wait.New(api.ProjectReleaseHeldSentence))
