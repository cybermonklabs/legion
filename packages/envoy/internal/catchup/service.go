// Package catchup is Envoy's read service. A session of the native path stores nothing itself: it sends
// a heartbeat for each of its processes, and the service writes the process's presence and answers.
//
// It uses two logins. The answering one takes the heartbeats and answers them, and has no right on any
// store. The storage one writes, and can answer nobody.
package catchup

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/natsconn"
	"github.com/sjawhar/envoy/natscred"
)

// StopLimit is how long a stop lasts at most. It is for the heartbeats that the service has taken.
const StopLimit = 10 * time.Second

const (
	storeTimeout = 3 * time.Second
	askLimit     = 500 * time.Millisecond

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
	stopping      atomic.Bool
	attendance    attendance
	beside        sync.WaitGroup

	inside        chan struct{}
	places        chan struct{}
	requestPlaces *stores.Places
	wave          chan struct{}

	mu               sync.Mutex
	first            *logins
	logins           *logins
	apartUntil       time.Time
	status           string
	why              string
	failure          failure
	presenceStoredAt time.Time
	recordedAt       time.Time
	recordsSince     time.Time
	waiting          string
	recordRead       bool
}

type failure struct {
	at  time.Time
	err error
}

// New is a replica that Run has not started.
func New(settings Values, logger *slog.Logger, c clock.Clock) *Service {
	s := &Service{
		settings:      settings,
		logger:        logger,
		clock:         c,
		registry:      metrics.New(),
		token:         natscred.ServiceFile(settings.TokenFile, tokenFileSetting),
		refused:       make(chan error, 1),
		inside:        make(chan struct{}, requestsAtOnce),
		places:        make(chan struct{}, writesAtOnce),
		requestPlaces: stores.NewPlaces(),
		status:        listenerwire.HealthStarting,
		why:           "the store has not answered yet",
	}
	s.series = newSeries(s)
	return s
}

// Run signs both logins in, answers heartbeats until ctx ends, and then stops within StopLimit. It
// returns an error where the server refuses a login its subscription, since the replica can then take no
// heartbeat, and where the stop did not end in time.
func (s *Service) Run(ctx context.Context) error {
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	ended := make(chan error, 1)
	go func() { ended <- s.work(ctx) }()
	var refused error
	select {
	case err := <-ended:
		return err
	case refused = <-s.refused:
	case <-ctx.Done():
	}
	s.stopping.Store(true)
	stop()
	select {
	case err := <-ended:
		return errors.Join(refused, err)
	case <-time.After(StopLimit):
		return errors.Join(refused, fmt.Errorf("the stop did not end within %s, so a heartbeat may be without an answer", StopLimit))
	}
}

func (s *Service) work(ctx context.Context) error {
	p, err := unlessEnded(ctx, func() (*logins, error) { return s.newLogins(ctx) })
	if err == nil {
		err = s.goOnWith(ctx, p)
	}
	if err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return err
	}
	var kept sync.WaitGroup
	kept.Go(func() { s.keepRecord(ctx) })
	kept.Go(func() { s.keepNoting(ctx) })
	kept.Go(func() { s.renewLogins(ctx) })
	kept.Wait()
	err = s.leave(ctx, s.standing())
	s.beside.Wait()
	return err
}

func (s *Service) answerRefused(err error) {
	s.series.answersRefused.Inc()
	s.refusedAnswer.Do(func() {
		s.logger.Error("the NATS server refuses the answers of catch-up, so no session hears whether its presence stands", "error", err)
	})
}

func (l *login) trouble(limit <-chan time.Time) string {
	answer := l.asked.DoChan("", func() (any, error) {
		if l.IsConnected() {
			return "", nil
		}
		if err := l.LastError(); err != nil {
			return fmt.Sprintf("%s has no connection to NATS: %s", l.user, natsconn.ConnectionClass(err)), nil
		}
		return l.user + " has no connection to NATS", nil
	})
	select {
	case found := <-answer:
		return found.Val.(string)
	case <-limit:
		return l.user + " waits for a NATS server that does not answer"
	}
}

func refusesSubscription(err error) bool {
	return errors.Is(err, nats.ErrPermissionViolation) && strings.Contains(err.Error(), `Subscription to "`)
}

func (s *Service) report(status, why string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.status, s.why = status, why
}

func (s *Service) health() listenerwire.Health {
	if s.stopping.Load() {
		return listenerwire.Health{Status: listenerwire.HealthDegraded, Error: "stopping"}
	}
	s.mu.Lock()
	health, p := listenerwire.Health{Status: s.status, Error: s.why}, s.logins
	if p == nil {
		p = s.first
	}
	s.mu.Unlock()
	if p == nil || health.Status == listenerwire.HealthDegraded {
		return health
	}
	limit := time.NewTimer(askLimit)
	defer limit.Stop()
	for _, l := range p.both() {
		trouble := l.trouble(limit.C)
		if trouble == "" {
			continue
		}
		if health.Status == listenerwire.HealthHealthy {
			health.Status = listenerwire.HealthDegraded
		}
		health.Error = trouble
		return health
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
