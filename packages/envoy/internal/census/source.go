package census

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/session"
)

const observeBound = 5 * time.Second

// listenerSource reads the two caches the listener already keeps: no watcher of its own.
type listenerSource struct {
	sessions      *session.SessionRegistry
	known         *session.KnownSessions
	registrations map[string]session.Registration
}

func newListenerSource(sessions *session.SessionRegistry, known *session.KnownSessions) *listenerSource {
	return &listenerSource{sessions: sessions, known: known, registrations: make(map[string]session.Registration)}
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
	s.sessions.CopyRegistrations(s.registrations)
	s.known.EachKnown(func(id string, written time.Time) { yield(id, s.registrations[id], written) })
}

func (s *listenerSource) liveWindow() time.Duration {
	live, _ := s.sessions.Windows()
	return live
}
