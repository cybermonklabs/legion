package api

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
)

// dashboardBuildWatchRetry is how long the build watch waits before it reads the live builds again
// after a read failed: no notification asks for that read again.
const dashboardBuildWatchRetry = time.Second

// runDashboardBuildWatch tells this process's open pages of another build which one build the
// fleet serves, and closes their sockets once that build retires, until ctx ends. It passes over
// the fleet (tellPagesOfTheLiveBuild) as it starts, on each signal of wake, and when the one live
// build retires. In a process, wake is the shared listener's wake on DashboardBuildsChannel
// (pglisten.Hub.Wake): the registry notifies it when a process of a dashboard build leaves, which is
// what makes the fleet serve one build, and the hub signals it after each LISTEN that succeeds too,
// so a leaving announced while the listener had no connection is caught up after the reconnect.
// The retirement is a moment no notification marks, so the watch arms a timer on the server's
// clock for it, and only while a page of another build is open here. A process gone without
// deregistering leaves the registry only at its prune (processes.PruneAge), so its leaving is told
// then.
func (s *server) runDashboardBuildWatch(ctx context.Context, wake <-chan struct{}) {
	var due clock.Timer
	defer func() {
		if due != nil {
			due.Stop()
		}
	}()
	for {
		wait, err := s.tellPagesOfTheLiveBuild(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			s.log().Warn("dispatch: build watch: could not read the live dashboard builds", "error", err)
			wait = dashboardBuildWatchRetry
		}
		if due != nil {
			due.Stop()
			due = nil
		}
		var fire <-chan time.Time
		if wait > 0 {
			due = s.clock().NewTimer(wait)
			fire = due.C()
		}
		select {
		case <-ctx.Done():
			return
		case <-wake:
		case <-fire:
		}
	}
}

// tellPagesOfTheLiveBuild is one pass of the build watch over this process's open live sockets.
// While the live server processes serve one build (oneLiveBuild), each socket whose page names
// another build's entry chunk is told which build that is (update_available, once per live build),
// or, once that build is past buildRetiredAfter, closed as retired with
// contracts.LiveSocketBuildRetiredClose, as a socket of such a page opening then is. It answers how
// long until that build retires while it told a page that is not yet retired, and zero otherwise:
// while two builds or none are live nothing is told, since a reload could land on either.
func (s *server) tellPagesOfTheLiveBuild(ctx context.Context) (time.Duration, error) {
	live, retiresIn, ok, err := s.oneLiveBuild(ctx)
	if err != nil || !ok {
		return 0, err
	}
	told := false
	for _, socket := range s.liveSockets.all() {
		if socket.build == live || len(socket.build) > pageBuildMaxBytes || !dashboardEntryChunk.MatchString(socket.build) {
			continue
		}
		if retiresIn < 0 {
			s.log().Info("dispatch: live socket closed: its page's build is retired", "live_entry", live, "web_build", accesslog.Clip(socket.build))
			socket.shutWith(contracts.LiveSocketBuildRetiredClose, liveSocketBuildRetiredReason)
			continue
		}
		socket.tell(live)
		told = true
	}
	if !told {
		return 0, nil
	}
	return retiresIn, nil
}
