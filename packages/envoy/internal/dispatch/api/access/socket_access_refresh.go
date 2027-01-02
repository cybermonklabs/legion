package access

import (
	"cmp"
	"context"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/access"
)

const socketAccessRefreshInterval = 5 * time.Second

// A page waits for at most two shared reads, so where both hang it falls back before the next socketAccessRefreshInterval.
const restrictionsReadLimit = 2 * time.Second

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
	bounded, cancel := checks.WithTimeout(s.Lifetime, socketAccessRefreshInterval)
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

func (s *Server) restrictionsFromNow(ctx context.Context) (access.Restrictions, error) {
	return s.Restrictions.Get(ctx, func(work func()) bool { return s.GoReadWorker(s.Lifetime, work) }, func() (access.Restrictions, error) {
		bounded, cancel := cmp.Or[clock.Clock](s.Deps.SocketAccessClock, clock.Real()).WithTimeout(s.Lifetime, restrictionsReadLimit)
		defer cancel()
		restrictions, err := access.ReadRestrictions(bounded, s.Database())
		if err != nil && s.Lifetime.Err() == nil {
			s.Log().Warn("dispatch: could not read the restrictions that open views share, so each view that waited reads its own reader", "error", err)
		}
		return restrictions, err
	})
}
