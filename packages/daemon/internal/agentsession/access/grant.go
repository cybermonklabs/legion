package access

import (
	"errors"
	"fmt"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
)

// Endpoint is how a caller reaches the gateway directly.
type Endpoint string

const (
	EndpointStdio    Endpoint = "stdio"
	EndpointListener Endpoint = "listener"
)

// Grant lets a service on one endpoint act for the people or sessions its patterns name:
// "person:*", "session:*", or one exact "person:<email>" or "session:<uuid>". A service acts for
// no one unless its configuration grants it.
type Grant struct {
	Endpoint Endpoint
	Actors   []string
}

// Covers reports whether g lets its holder, connected on endpoint, act for a.
func (g Grant) Covers(endpoint Endpoint, a event.Actor) bool {
	if g.Endpoint != endpoint || a.Via != "" {
		return false
	}
	for _, pattern := range g.Actors {
		if pattern == string(a.Kind)+":*" || pattern == a.String() {
			return true
		}
	}
	return false
}

// Check refuses a grant its holder may not hold: one on a caller that is no service, on the
// migration marker, on an endpoint other than the listener, or a pattern that names no person or
// session.
func (g Grant) Check(holder event.Actor) error {
	if len(g.Actors) == 0 {
		return nil
	}
	switch {
	case holder.Kind != event.ActorService:
		return fmt.Errorf("%s may not act for others: only a service may hold acts_for", holder)
	case holder.IsUnrecorded():
		return fmt.Errorf("%s is reserved for migrated records and may not act for others", holder)
	case g.Endpoint != EndpointListener:
		return fmt.Errorf("%s: the %q endpoint takes no acts_for; only a listener caller may act for others", holder, g.Endpoint)
	}
	for _, pattern := range g.Actors {
		if err := checkPattern(pattern); err != nil {
			return fmt.Errorf("%s acts_for %q: %w", holder, pattern, err)
		}
	}
	return nil
}

func checkPattern(pattern string) error {
	kind, id, _ := strings.Cut(pattern, ":")
	if k := event.ActorKind(kind); k != event.ActorPerson && k != event.ActorSession {
		return errors.New("name person:*, session:*, person:<email> or session:<uuid>")
	}
	if id == "*" {
		return nil
	}
	if a, err := event.ParseActor(pattern); err != nil || !a.CanAct() {
		return fmt.Errorf("it is no valid %s", kind)
	}
	return nil
}
