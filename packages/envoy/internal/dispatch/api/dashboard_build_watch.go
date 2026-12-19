package api

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
)

// dashboardBuildWatchRetry is how long the build watch waits before it reads the live builds again
// after a read failed: no notification asks for that read again.
const dashboardBuildWatchRetry = time.Second

// runDashboardBuildWatch tells this process's open pages of another build which one build the
// fleet serves, and closes their sockets once that build retires, until ctx ends: a woken loop
// (duty.RunWoken) whose pass is tellPagesOfTheLiveBuild, run as it starts, on each signal of wake,
// and when the one live build retires. In a process, wake is the shared listener's wake on
// DashboardBuildsChannel (pglisten.Hub.Wake): the registry notifies it when a process of a
// dashboard build joins or leaves, which is what makes the fleet serve one build, and the hub
// signals it after each LISTEN that succeeds too, so a change announced while the listener had no
// connection is caught up after the reconnect.
// The retirement is a moment no notification marks, so each pass that finds one build not yet
// retired asks for a pass at that moment on the server's clock, whether or not a page of another
// build is open here: a tab whose socket a stopping process closed reconnects to this one after
// the watch's pass, and is told as its socket opens, and that pass closes it at the retirement
// all the same. That costs each process one more pass for each deploy. A process gone without
// deregistering leaves the registry only at its prune (processes.PruneAge), so its leaving is told
// then.
func (s *server) runDashboardBuildWatch(ctx context.Context, wake <-chan struct{}) {
	duty.RunWoken(ctx, duty.WokenLoop{
		Wake:  wake,
		Clock: s.clock(),
		Pass: func(ctx context.Context) time.Time {
			wait, err := s.tellPagesOfTheLiveBuild(ctx)
			if err != nil {
				if ctx.Err() != nil {
					return time.Time{}
				}
				s.log().Warn("dispatch: build watch: could not read the live dashboard builds", "error", err)
				wait = dashboardBuildWatchRetry
			}
			if wait <= 0 {
				return time.Time{}
			}
			return s.clock().Now().Add(wait)
		},
	})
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
		tell, retire := pageVerdict(socket.build, live, retiresIn)
		switch {
		case retire:
			s.logRetiredSocket(live, socket.build)
			socket.shutWith(contracts.LiveSocketBuildRetiredClose, liveSocketBuildRetiredReason)
		case tell:
			socket.tell(live)
		}
	}
	return max(retiresIn, 0), nil
}

// tellOrRetireOpened is the build watch's step for a socket just added to the set, read from the
// registry after the add, so a pass of the watch that ran before the add cannot leave it untold or
// open past its build's retirement: it tells the socket's page of the one live build, or closes
// the socket unserved with 4002 where the page's build is retired and answers true, for the open
// path to serve it no further. A read that fails tells nothing and retires nothing; the watch's
// next pass covers the socket.
func (s *server) tellOrRetireOpened(ctx context.Context, socket *liveSocket) (closed bool) {
	live, retiresIn, ok, err := s.oneLiveBuild(ctx)
	if err != nil {
		s.log().Warn("dispatch: live socket: could not read the live dashboard builds", "error", err)
		return false
	}
	if !ok {
		return false
	}
	tell, retire := pageVerdict(socket.build, live, retiresIn)
	if retire {
		s.logRetiredSocket(live, socket.build)
		socket.closeUnserved(contracts.LiveSocketBuildRetiredClose, liveSocketBuildRetiredReason)
		return true
	}
	if tell {
		socket.tell(live)
	}
	return false
}

// pageVerdict is what a page of build is owed while the fleet serves one build, live, which
// retires in retiresIn: nothing for the live build's own page or a value that names no entry chunk
// (namesEntryChunk); a close as retired once retiresIn is zero or less; and otherwise the
// update_available frame naming live.
func pageVerdict(build, live string, retiresIn time.Duration) (tell, retire bool) {
	if build == live || !namesEntryChunk(build) {
		return false, false
	}
	if retiresIn <= 0 {
		return false, true
	}
	return true, false
}
