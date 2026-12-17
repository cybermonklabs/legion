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
// clock for it whenever the fleet serves one build not yet retired, whether or not a page of
// another build is open here: a tab whose socket a stopping process closed reconnects to this one
// after the watch's pass, and is told as its socket opens, and the timer closes it at the
// retirement all the same. That costs each process one more pass for each deploy. A process gone
// without deregistering leaves the registry only at its prune (processes.PruneAge), so its leaving
// is told then.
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
// long until that build retires while it is not yet retired, and zero otherwise: while two builds
// or none are live nothing is told, since a reload could land on either, and once the one build is
// retired no moment is left to wait for.
func (s *server) tellPagesOfTheLiveBuild(ctx context.Context) (time.Duration, error) {
	live, retiresIn, ok, err := s.oneLiveBuild(ctx)
	if err != nil || !ok {
		return 0, err
	}
	for _, socket := range s.liveSockets.all() {
		s.tellOrRetire(socket, live, retiresIn)
	}
	return max(retiresIn, 0), nil
}

// tellOpenedSocket is tellPagesOfTheLiveBuild's step for one socket just added to the set, read
// from the registry after the add, so a pass of the watch that ran before the add cannot leave it
// untold or open past its build's retirement. A read that fails tells nothing; the watch's next
// pass covers the socket.
func (s *server) tellOpenedSocket(ctx context.Context, socket *liveSocket) {
	live, retiresIn, ok, err := s.oneLiveBuild(ctx)
	if err != nil {
		s.log().Warn("dispatch: live socket: could not read the live dashboard builds", "error", err)
		return
	}
	if ok {
		s.tellOrRetire(socket, live, retiresIn)
	}
}

// tellOrRetire tells socket which one build the fleet serves, live, or closes it as retired once
// that build is past buildRetiredAfter (retiresIn zero or less), where its page names another
// build's entry chunk; any other socket it leaves as it is.
func (s *server) tellOrRetire(socket *liveSocket, live string, retiresIn time.Duration) {
	if socket.build == live || len(socket.build) > pageBuildMaxBytes || !dashboardEntryChunk.MatchString(socket.build) {
		return
	}
	if retiresIn <= 0 {
		s.log().Info("dispatch: live socket closed: its page's build is retired", "live_entry", live, "web_build", accesslog.Clip(socket.build))
		socket.shutWith(contracts.LiveSocketBuildRetiredClose, liveSocketBuildRetiredReason)
		return
	}
	socket.tell(live)
}
