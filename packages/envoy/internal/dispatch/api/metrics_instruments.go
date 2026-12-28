package api

import (
	"cmp"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/metrics"
)

const (
	horizonLagSeconds   = "envoy_dispatch_horizon_lag_seconds"
	socketsGauge        = "envoy_dispatch_sockets"
	horizonObserveEvery = 5 * time.Second
)

func (s *server) registerInstruments(registry *metrics.Registry, set roles.Set) {
	if registry == nil {
		return
	}
	registry.NewGaugeSetFunc(socketsGauge,
		"Open WebSocket connections by kind: live, the GET /ws/live sockets from their upgrade to their close, a refused one waiting for its page's close reply included; document, the document sockets from their upgrade to their close, a refused one included",
		s.openSockets)
	if s.deps.Store == nil || !set.Has(roles.API) && !set.Has(roles.Worker) {
		return
	}
	registry.NewGaugeFunc(horizonLagSeconds,
		"Seconds the oldest observation of the event log's safe horizon has waited to be proven, in whole seconds: how long the oldest open event write has held every live reader of the event log back; 0 when none waits",
		func() int64 { return int64(s.horizon().Lag() / time.Second) })
	s.horizonObserver.Go(s.observeHorizon)
}

func (s *server) openSockets() []metrics.GaugeSample {
	samples := []metrics.GaugeSample{{Labels: [][2]string{{"kind", "live"}}, Value: s.upgradedLiveSockets.Load()}}
	if documents, ok := s.deps.Docs.(interface{ DocumentSockets() int64 }); ok {
		samples = append(samples, metrics.GaugeSample{Labels: [][2]string{{"kind", "document"}}, Value: documents.DocumentSockets()})
	}
	return samples
}

func (s *server) observeHorizon() {
	ticks := clock.NewTicker(cmp.Or[clock.Clock](s.deps.HorizonClock, clock.Real()), horizonObserveEvery, false)
	defer ticks.Stop()
	for {
		select {
		case <-s.lifetime.Done():
			return
		case <-ticks.C():
			ticks.Took()
			_, _ = s.horizon().Safe(s.lifetime)
			ticks.Next()
		}
	}
}
