package main

import (
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire"
)

const listenerCredentialWait = 180 * time.Second

type natsStart struct {
	wait    time.Duration
	once    sync.Once
	began   time.Time
	refusal atomic.Pointer[string]
	clock   clock.Clock
	extra   []bus.ConnectOption
}

func newNATSStart(wait time.Duration) *natsStart {
	return &natsStart{wait: wait, clock: clock.Real()}
}

func (s *natsStart) options() []bus.ConnectOption {
	wait := storeRequestWait()
	return append([]bus.ConnectOption{bus.WithCredentialWait(s.waitLeft(), s.refused, s.admitted), bus.WithRequestWait(wait), bus.WithStartHangGuard(wait), bus.WithBucketReadTimeout(wait)}, s.extra...)
}

func (s *natsStart) waitLeft() time.Duration {
	s.once.Do(func() { s.began = s.clock.Now() })
	return s.wait - s.clock.Now().Sub(s.began)
}

func (s *natsStart) refused(err error) {
	text := err.Error()
	s.refusal.Store(&text)
}

func (s *natsStart) admitted() { s.refusal.Store(nil) }

func startFailureLine(err error, start *natsStart, environment func(string) (string, bool)) string {
	line := fmt.Sprintf("connect to NATS and reconcile the %s stream: %v", bus.Stream, err)
	if start.refusal.Load() != nil {
		line += "; the NATS credential: " + bus.CredentialName(environment)
	}
	return line
}

func (s *natsStart) healthz(next http.Handler, issuers func(*listenerwire.Health)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		refusal := s.refusal.Load()
		if refusal == nil {
			next.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		writeHealth(w, healthAnswer{http.StatusServiceUnavailable, listenerwire.Health{
			Status: listenerwire.HealthUnhealthy,
			Error:  "nats credential refused: " + *refusal,
		}}, issuers)
	})
}

func registerProbeRoutes(mux *http.ServeMux, deps *atomic.Pointer[listenerDeps], missing *missingBuckets, start *natsStart, issuers func(*listenerwire.Health)) {
	mux.Handle("/healthz", start.healthz(healthzHandler(deps, missing, issuers), issuers))
	mux.HandleFunc("/livez", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
}
