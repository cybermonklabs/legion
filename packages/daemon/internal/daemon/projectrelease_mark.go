package daemon

import (
	"context"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/wait"
)

type projectRelease struct {
	marked       atomic.Bool
	hook         atomic.Pointer[releaseAskHook]
	finishedActs atomic.Bool
	unmarked     func()
	sweepingOnce sync.Once
	sweeping     chan struct{}
}

// mark begins a release's pause of the project's starts. It refuses while another release holds the
// pause, and a new release starts with no hook and with its acts unfinished.
func (r *projectRelease) mark() bool {
	if !r.marked.CompareAndSwap(false, true) {
		return false
	}
	r.hook.Store(nil)
	r.finishedActs.Store(false)
	return true
}

// episode is the id of the release whose pause holds the project's starts, once that release is
// recorded.
func (r *projectRelease) episode() (int64, bool) {
	hook := r.recordedHook()
	if hook == nil || !r.held() {
		return 0, false
	}
	return hook.id, true
}

// complete ends the pause of release id, and of no other release: the completion of an earlier
// release leaves a later release's pause standing. It reports whether this call ended the pause,
// which happens once for each release.
func (r *projectRelease) complete(id int64) bool {
	if r == nil {
		return false
	}
	hook := r.hook.Load()
	if hook == nil || hook.id != id || !r.marked.Load() || !r.hook.CompareAndSwap(hook, nil) {
		return false
	}
	r.unmark()
	return true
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

func projectReleaseRound(id int64) string {
	return "release:" + strconv.FormatInt(id, 10)
}

var errProjectReleased = wait.Routine(wait.New(api.ProjectReleaseHeldSentence))
