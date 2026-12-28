// Package catchup is Envoy's read service. A session of the native path stores nothing itself: it sends
// a heartbeat for each of its processes, and the service writes the process's presence and answers.
//
// It uses two logins. The answering one takes the heartbeats and answers them, and has no right on any
// store. The storage one writes, and can answer nobody.
package catchup

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/natscred"
)

// StopLimit is how long a stop waits for the heartbeats that the service has taken.
const StopLimit = 10 * time.Second

const (
	storeTimeout = 3 * time.Second

	requestsAtOnce = 1 << 15
	pendingBytes   = 64 << 20
)

// Service is one replica of the read service. New makes it and Run runs it, once.
type Service struct {
	settings Values
	logger   *slog.Logger
	clock    clock.Clock
	registry *metrics.Registry
	series   series
	token    natscred.TokenReader

	refused       chan error
	refusedAnswer sync.Once
	attendance    attendance
	beside        sync.WaitGroup

	inside chan struct{}
	places chan struct{}

	mu           sync.Mutex
	logins       *logins
	status       string
	why          string
	failure      failure
	recordedAt   time.Time
	recordsSince time.Time
	waiting      string
}

type failure struct {
	at  time.Time
	err error
}

// New is a replica that Run has not started.
func New(settings Values, logger *slog.Logger, c clock.Clock) *Service {
	s := &Service{
		settings: settings,
		logger:   logger,
		clock:    c,
		registry: metrics.New(),
		token:    natscred.ServiceFile(settings.TokenFile, tokenFileSetting),
		refused:  make(chan error, 1),
		inside:   make(chan struct{}, requestsAtOnce),
		places:   make(chan struct{}, writesAtOnce),
		status:   listenerwire.HealthStarting,
	}
	s.series = newSeries(s)
	return s
}

// Run signs both logins in, answers heartbeats until ctx ends, and then stops within StopLimit. It
// returns an error where the server refuses a login its subscription, since the replica can then take no
// heartbeat, and where the stop did not end in time.
func (s *Service) Run(ctx context.Context) error {
	p, err := s.newLogins(ctx)
	if err == nil {
		err = s.goOnWith(ctx, p)
	}
	if err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return err
	}
	s.report(listenerwire.HealthStarting, "the store has not answered yet")
	working, end := context.WithCancel(ctx)
	defer end()
	var work sync.WaitGroup
	work.Go(func() { s.keepRecord(working) })
	work.Go(func() { s.keepNoting(working) })
	work.Go(func() { s.renewLogins(working) })
	var refused error
	select {
	case <-ctx.Done():
	case refused = <-s.refused:
	}
	end()
	work.Wait()
	s.report(listenerwire.HealthDegraded, "stopping")
	err = s.leave(ctx, s.standing())
	s.beside.Wait()
	return errors.Join(refused, err)
}

func (s *Service) answerRefused(err error) {
	s.series.answersRefused.Inc()
	s.refusedAnswer.Do(func() {
		s.logger.Error("the NATS server refuses the answers of catch-up, so no session hears whether its presence stands", "error", err)
	})
}

func noConnection(user string) string { return user + " has no connection to NATS" }

func refusesSubscription(err error) bool {
	return errors.Is(err, nats.ErrPermissionViolation) && strings.Contains(err.Error(), `Subscription to "`)
}

func (s *Service) report(status, why string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.status, s.why = status, why
}

func (s *Service) health() listenerwire.Health {
	s.mu.Lock()
	health := listenerwire.Health{Status: s.status, Error: s.why}
	s.mu.Unlock()
	if health.Status != listenerwire.HealthHealthy {
		return health
	}
	for _, l := range s.standing().both() {
		if !l.IsConnected() {
			return listenerwire.Health{Status: listenerwire.HealthDegraded, Error: noConnection(l.user)}
		}
	}
	return health
}

// Handler serves /healthz, /readyz and /metrics.
func (s *Service) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.Handle("GET /metrics", s.registry.Handler())
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { writeHealth(w, http.StatusOK, s.health()) })
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, _ *http.Request) {
		health, status := s.health(), http.StatusOK
		if health.Status != listenerwire.HealthHealthy {
			status = http.StatusServiceUnavailable
		}
		writeHealth(w, status, health)
	})
	return mux
}
