package main

import (
	"fmt"
	"log"
	"log/slog"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/config"
	"github.com/sjawhar/envoy/internal/logging"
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
	s.once.Do(func() { s.began = s.clock.Now() })
	wait := storeRequestWait()
	return append([]bus.ConnectOption{bus.WithCredentialWait(s.wait-s.clock.Now().Sub(s.began), s.refused, s.admitted), bus.WithRequestWait(wait), bus.WithStartHangGuard(wait), bus.WithBucketReadTimeout(wait)}, s.extra...)
}

func (s *natsStart) refused(err error) {
	text := err.Error()
	s.refusal.Store(&text)
}

func (s *natsStart) admitted() { s.refusal.Store(nil) }

func (s *natsStart) refusedCredential(environment func(string) (string, bool)) []slog.Attr {
	if s.refusal.Load() == nil {
		return nil
	}
	return []slog.Attr{slog.String("nats_credential", bus.CredentialName(environment))}
}

func (s *natsStart) stepFailed(logger *logging.Logger, message string, err error, environment func(string) (string, bool)) {
	logger.Error(message, append([]slog.Attr{slog.String("error", err.Error())}, s.refusedCredential(environment)...)...)
}

func startFailureLine(err error, start *natsStart, environment func(string) (string, bool)) string {
	line := fmt.Sprintf("connect to NATS and reconcile the %s stream: %v", bus.Stream, err)
	if start.refusal.Load() != nil {
		line += "; the NATS credential: " + bus.CredentialName(environment)
	}
	return line
}

func openListenerBus(cfg config.Service, edge *edgeGrant, instance string, start *natsStart, lines *log.Logger, environment func(string) (string, bool), exit func(int), options ...bus.ConnectOption) (*bus.Client, error) {
	client, err := connectListenerBus(cfg, edge, instance, start, options...)
	if err != nil {
		lines.Print(startFailureLine(err, start, environment))
		exit(1)
	}
	return client, err
}

func startSessionDelivery(cfg config.Service, inactiveThreshold time.Duration, stream *bus.Client, logger *logging.Logger, edge *edgeGrant, start *natsStart) (*sessionDelivery, error) {
	options := append(append(edge.connectOptions(), start.options()...), sessionPullExpiresOptions()...)
	options = append(options, bus.WithConsumerNames(cfg.ConsumerNames))
	delivery, err := connectSessionDelivery(cfg.NATSURLs, inactiveThreshold, stream, logger, options...)
	if err != nil {
		return nil, err
	}
	if cfg.NoSessionConsumerGrant {
		delivery.noConsumerGrant = true
		logger.Info("the NATS user holds no session-consumer grant, so this listener makes none of the calls the setting names (deploy/README.md)",
			slog.String("setting", bus.NoSessionConsumerGrantEnvVar))
	}
	return delivery, nil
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

func registerProbeRoutes(mux *http.ServeMux, deps *atomic.Pointer[listenerDeps], missing *missingBuckets, starting *atomic.Pointer[startingListener], start *natsStart, issuers func(*listenerwire.Health)) {
	mux.Handle("/healthz", start.healthz(healthzHandler(deps, missing, starting, issuers), issuers))
	mux.HandleFunc("/livez", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
}
