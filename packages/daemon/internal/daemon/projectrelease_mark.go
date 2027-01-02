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
	// episodeID is the id of the release that holds the mark, once that release is recorded, and 0
	// before.
	episodeID    atomic.Int64
	unmarked     func()
	sweepingOnce sync.Once
	sweeping     chan struct{}
}

// mark begins a release's pause of the project's starts. It refuses while another release holds the
// pause, and a new release starts with no release recorded and with its acts unfinished.
func (r *projectRelease) mark() bool {
	if !r.marked.CompareAndSwap(false, true) {
		return false
	}
	r.episodeID.Store(0)
	r.finishedActs.Store(false)
	return true
}

<<<<<<< d7f5da718df4ebf940b9d8186597fc4b43019760
// recorded names release id as the release that holds the mark.
func (r *projectRelease) recorded(id int64) {
	r.episodeID.Store(id)
}

// episode is the id of the release whose pause holds the project's starts, once that release is
// recorded.
func (r *projectRelease) episode() (int64, bool) {
	if r == nil {
		return 0, false
	}
	id := r.episodeID.Load()
	if id == 0 || !r.held() {
		return 0, false
	}
	return id, true
}

// complete ends the pause of release id, and of no other release: the completion of an earlier
// release leaves a later release's pause standing. It reports whether this call ended the pause,
// which happens once for each release.
func (r *projectRelease) complete(id int64) bool {
	if r == nil || id == 0 || !r.marked.Load() || !r.episodeID.CompareAndSwap(id, 0) {
		return false
	}
	r.unmark()
	return true
}

=======
>>>>>>> 25a2c6a345b4e935f07110a5775d7ee60210e3bb
func (r *projectRelease) finish() {
	r.finishedActs.Store(true)
}

func (r *projectRelease) finished() bool {
	return r != nil && r.finishedActs.Load()
}

func (r *projectRelease) unmark() {
<<<<<<< d7f5da718df4ebf940b9d8186597fc4b43019760
	r.episodeID.Store(0)
=======
>>>>>>> 25a2c6a345b4e935f07110a5775d7ee60210e3bb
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
