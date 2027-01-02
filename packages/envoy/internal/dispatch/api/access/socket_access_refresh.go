package access

import (
	"cmp"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const socketAccessRefreshInterval = 5 * time.Second

func (s *Server) StartSocketAccessRefresh() {
	s.SocketAccessRefresh.Go(s.keepSocketAccessFresh)
}

func (s *Server) keepSocketAccessFresh() {
	checks := cmp.Or[clock.Clock](s.Deps.SocketAccessClock, clock.Real())
	ticks := clock.NewTicker(checks, socketAccessRefreshInterval, false)
	defer ticks.Stop()
	var restricted bool
	for {
		select {
		case <-s.Lifetime.Done():
			return
		case <-ticks.C():
			ticks.Took()
			restricted = s.refreshSocketAccess(checks, restricted)
			ticks.Next()
		}
	}
}

func (s *Server) refreshSocketAccess(checks clock.Clock, before bool) (restricted bool) {
	if s.UpgradedLiveSockets.Load() == 0 {
		return before
	}
	if before {
		s.SocketAccess.Invalidate()
	}
	bounded, cancel := checks.WithTimeout(store.OnLivePool(s.Lifetime), socketAccessRefreshInterval)
	defer cancel()
	restricted, err := access.Restricts(bounded, s.Deps.Store.Pool)
	if err != nil {
		if s.Lifetime.Err() == nil {
			s.Log().Warn("dispatch: could not read whether access is restricted, so the answer of the last check stands", "restricted", before, "error", err)
		}
		restricted = before
	}
	if restricted != before {
		s.SocketAccess.Invalidate()
	}
	return restricted
}
