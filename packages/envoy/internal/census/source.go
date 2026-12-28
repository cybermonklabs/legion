package census

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
)

const observeBound = 5 * time.Second

type registryCache interface {
	Observe(context.Context, time.Duration) (kvwatch.Observation, error)
	Windows() (live, horizon time.Duration)
	OnChange(func(session.Change)) (stop func())
	OnLapse(func(sessionID string)) (stop func())
	OnDelete(func(sessionID string)) (stop func())
	CachedRegistration(sessionID string) (session.Registration, bool)
	CopyRegistrations(into map[string]session.Registration)
}

type listenerSource struct {
	sessions registryCache
	known    *session.KnownSessions
	stops    []func()

	mu            sync.Mutex
	registrations map[string]session.Registration
	machines      []string
	writes        []int64
	unexpected    int64
	olderBuild    int64
}

func newListenerSource(sessions registryCache, known *session.KnownSessions, machines []string) *listenerSource {
	s := &listenerSource{sessions: sessions, known: known, registrations: make(map[string]session.Registration), machines: machines, writes: make([]int64, len(machines))}
	s.mu.Lock()
	s.stops = append(s.stops, sessions.OnChange(func(change session.Change) { s.settle(change.SessionID) }), sessions.OnLapse(s.settle), sessions.OnDelete(s.settle))
	sessions.CopyRegistrations(s.registrations)
	for _, registration := range s.registrations {
		s.recordLocked(registration)
	}
	s.mu.Unlock()
	return s
}

func (s *listenerSource) stop() {
	for _, stop := range s.stops {
		stop()
	}
}

func (s *listenerSource) settle(sessionID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	registration, found := s.sessions.CachedRegistration(sessionID)
	if !found {
		delete(s.registrations, sessionID)
		return
	}
	s.registrations[sessionID] = registration
	s.recordLocked(registration)
}

func (s *listenerSource) recordLocked(registration session.Registration) {
	if at := slices.Index(s.machines, registration.MachineID); at >= 0 {
		s.writes[at] = max(s.writes[at], registration.UpdatedAt)
	} else {
		s.unexpected = max(s.unexpected, registration.UpdatedAt)
	}
	if registration.WrittenAt != registration.UpdatedAt && registration.UpdatedAt > s.olderBuild {
		s.olderBuild = registration.UpdatedAt
	}
}

func (s *listenerSource) observe(ctx context.Context) (continuity, error) {
	registry, err := s.sessions.Observe(ctx, observeBound)
	if err != nil {
		return continuity{}, err
	}
	known, err := s.known.Observe(ctx, observeBound)
	if err != nil {
		return continuity{}, err
	}
	return continuity{Sessions: registry.Generation, Known: known.Generation, CaughtUp: registry.CaughtUp && known.CaughtUp && s.known.Opened()}, nil
}

func (s *listenerSource) visit(yield func(string, session.Registration, time.Time)) {
	s.known.EachKnown(func(id string, written time.Time) {
		s.mu.Lock()
		registration := s.registrations[id]
		s.mu.Unlock()
		yield(id, registration, written)
	})
}

func (s *listenerSource) writesSince(start int64, machine func(string)) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	since := start / int64(time.Millisecond)
	for at, updated := range s.writes {
		if updated >= since {
			machine(s.machines[at])
		}
	}
	if s.unexpected >= since {
		machine("")
	}
	return s.olderBuild >= since
}

func (s *listenerSource) liveWindow() time.Duration {
	live, _ := s.sessions.Windows()
	return live
}
