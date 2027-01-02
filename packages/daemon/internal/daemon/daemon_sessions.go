package daemon

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/notify"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
)

func cleanSessionStop(inFlight *sessionStopsInFlight, envoyURL string, credential listenerCredential, log *slog.Logger) func(string) {
	if envoyURL == "" {
		return nil
	}
	stop := sessionStop{sessions: credential.publisher(envoyURL), log: log}
	return func(session string) {
		goneAt := time.Now()
		counted := inFlight.start()
		go func() {
			if counted {
				defer inFlight.end()
			}
			stop.send(session, goneAt)
		}()
	}
}

func (p plan) roleHolder(envoyURL string, pool *store.Pool, log *slog.Logger) func(ctx context.Context, role string) (notify.Holder, error) {
	if envoyURL == "" && p.roleService == nil {
		return nil
	}
	return p.roles(envoyURL, pool, log).RoleHolder
}

type sessionStopsInFlight struct {
	mu      sync.Mutex
	count   int
	waiting bool
	drained chan struct{}
}

func (s *sessionStopsInFlight) start() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.waiting {
		return false
	}
	s.count++
	return true
}

func (s *sessionStopsInFlight) end() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.count--
	if s.waiting && s.count == 0 {
		close(s.drained)
	}
}

func (s *sessionStopsInFlight) wait() {
	s.mu.Lock()
	if !s.waiting {
		s.waiting = true
		s.drained = make(chan struct{})
		if s.count == 0 {
			close(s.drained)
		}
	}
	drained := s.drained
	s.mu.Unlock()
	<-drained
}

type sessionStop struct {
	sessions *notify.HTTPPublisher
	log      *slog.Logger
	budget   time.Duration
}

func (s sessionStop) send(session string, goneAt time.Time) {
	budget := s.budget
	if budget == 0 {
		budget = cleanSessionStopBudget
	}
	ctx, cancel := context.WithTimeout(context.Background(), budget)
	defer cancel()
	registration, err := s.sessions.ReadSessionRegistration(ctx, session)
	if err != nil {
		s.log.Warn("the Envoy listener did not answer what a dead role's session registration is, so no clean stop was sent",
			"session", session, "error", err)
		return
	}
	if !registration.Registered {
		s.log.Info("the Envoy listener answered no registration of a dead role's session, so none was stopped", "session", session)
		return
	}
	stopped, err := s.sessions.DeleteSession(ctx, session, notify.DeleteConditions{
		ClientInstanceID:   registration.ClientInstanceID,
		NotRegisteredAfter: goneAt,
	})
	if err != nil {
		s.log.Warn("the Envoy listener did not confirm the clean stop of a dead role's session", "session", session, "error", err)
		return
	}
	if !stopped.Deleted {
		s.log.Info("the Envoy listener kept the registration of a dead role's session",
			"session", session, "goneAt", goneAt.UnixMilli(),
			"clientInstanceID", registration.ClientInstanceID, "lastSeen", registration.LastSeen,
			"reason", stopped.Reason)
		return
	}
	s.log.Info("the Envoy session of a role whose process is gone was stopped", "session", session)
}
