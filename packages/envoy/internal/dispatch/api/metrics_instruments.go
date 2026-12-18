package api

import (
	"cmp"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/metrics"
)

const (
	horizonLagSeconds = "envoy_dispatch_horizon_lag_seconds"
	socketsGauge      = "envoy_dispatch_sockets"
	// horizonObserveEvery is how often the server observes its horizon whatever its readers do
	// (observeHorizon): the horizon observes at most that much more often than its readers make
	// it, one transaction id each time, while its lag is never older than one tick.
	horizonObserveEvery = 5 * time.Second
)

// registerInstruments registers on registry the series of what this server holds: the open
// sockets by kind and, on a server with a Store, its event horizon's lag, which the server then
// observes every horizonObserveEvery until lifetime ends (observeHorizon). A nil registry
// registers nothing and starts nothing, as this package's tests run.
func (s *server) registerInstruments(registry *metrics.Registry) {
	if registry == nil {
		return
	}
	registry.NewGaugeSetFunc(socketsGauge,
		"Open WebSocket connections by kind: live, the GET /ws/live sockets from their upgrade to their close, a refused one waiting for its page's close reply included; document, the document sockets from their upgrade to their close, a refused one included",
		s.openSockets)
	if s.deps.Store == nil {
		return
	}
	registry.NewGaugeFunc(horizonLagSeconds,
		"Seconds the oldest observation of the event log's safe horizon has waited to be proven, in whole seconds: how long the oldest open event write has held every live reader of the event log back; 0 when none waits",
		func() int64 { return int64(s.horizon().Lag() / time.Second) })
	s.horizonObserver.Go(s.observeHorizon)
}

// openSockets is envoy_dispatch_sockets' series: the live sockets (upgradedLiveSockets) and,
// where Deps.Docs counts them, the document service's document sockets.
func (s *server) openSockets() []metrics.GaugeSample {
	samples := []metrics.GaugeSample{{Labels: [][2]string{{"kind", "live"}}, Value: s.upgradedLiveSockets.Load()}}
	if documents, ok := s.deps.Docs.(interface{ DocumentSockets() int64 }); ok {
		samples = append(samples, metrics.GaugeSample{Labels: [][2]string{{"kind", "document"}}, Value: documents.DocumentSockets()})
	}
	return samples
}

// observeHorizon runs one observation of the server's horizon (Safe) every horizonObserveEvery
// on Deps.HorizonClock until lifetime ends. Only a later observation proves a pending one, so
// without it a process whose readers stopped observing would read the lag of a writer long
// ended, rising for ever. Safe joins an observation already in flight, and logs one that fails.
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
