package platform

import (
	"cmp"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
)

const (
	horizonLagSeconds   = "envoy_dispatch_horizon_lag_seconds"
	horizonObserveEvery = 5 * time.Second
)

func (s *Server) StartHorizonObserver() {
	s.Deps.Metrics.NewGaugeFunc(horizonLagSeconds,
		"Seconds the oldest observation of the event log's safe horizon has waited to be proven, in whole seconds: how long the oldest open event write has held back the live stream and the other readers that read up to the safe horizon; 0 when none waits",
		func() int64 { return int64(s.Horizon().Lag() / time.Second) })
	s.HorizonObserver.Go(s.observeHorizon)
}

func (s *Server) observeHorizon() {
	ticks := clock.NewTicker(cmp.Or[clock.Clock](s.Deps.HorizonClock, clock.Real()), horizonObserveEvery, false)
	defer ticks.Stop()
	for {
		select {
		case <-s.Lifetime.Done():
			return
		case <-ticks.C():
			ticks.Took()
			_, _ = s.Horizon().Safe(s.Lifetime)
			ticks.Next()
		}
	}
}
