package core

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const keptSightTimeout = 5 * time.Second

// KeptSights holds, for each group of readers who see the same projects, the agents that the access rule
// last passed. A read asks for a new answer beside itself once the held one is as old as a listener's
// answer may get, and waits for the new one once the held one is twice as old.
type KeptSights struct {
	mu     sync.Mutex
	groups map[string]*groupSight
}

type groupSight struct {
	kept, asking *sightQuestion
}

type sightQuestion struct {
	begun time.Time
	ended chan struct{}
	seen  map[string]bool
	err   error
}

// KeptRosterVisibility is AgentRosterVisibility from the group's kept answer (KeptSights), so it can count an
// agent hidden since. Each agent that a request shows is asked for again.
func (s *Server) KeptRosterVisibility(ctx context.Context, ids []string) (rosterVisibility, error) {
	return s.rosterVisibilityBy(ctx, ids, false, s.keptVisibleSessions)
}

// RosterVisibilityAnew is AgentRosterVisibility for a caller whose kept answer proved wrong, which it drops.
func (s *Server) RosterVisibilityAnew(ctx context.Context, ids []string) (rosterVisibility, error) {
	viewer, err := s.RequestViewer(ctx)
	if err != nil {
		return rosterVisibility{}, err
	}
	s.KeptSights.mu.Lock()
	delete(s.KeptSights.groups, string(access.VisibilityArgument(sightGroupOf(viewer))))
	s.KeptSights.mu.Unlock()
	return s.AgentRosterVisibility(ctx, ids, false)
}

func sightGroupOf(viewer model.Viewer) model.Viewer {
	return model.Viewer{Open: viewer.Open, All: viewer.All, Sees: append(slices.Clone(viewer.Sees), viewer.Person+viewer.Session), AnyPrivate: viewer.AnyPrivate}
}

func (s *Server) keptVisibleSessions(ctx context.Context, ids []string, viewer model.Viewer) (map[string]bool, error) {
	if access.SeesEveryRow(viewer) || len(ids) == 0 {
		return s.projectVisibleSessions(ctx, ids, viewer)
	}
	kept, err := s.keptSight(ctx, ids, sightGroupOf(viewer))
	if err != nil {
		if s.Lifetime.Err() != nil {
			return s.projectVisibleSessions(ctx, ids, viewer)
		}
		return nil, err
	}
	seen := make(map[string]bool, len(kept))
	for _, id := range ids {
		if kept[id] || id == viewer.Session {
			seen[id] = true
		}
	}
	return seen, nil
}

func (s *Server) keptSight(ctx context.Context, ids []string, viewer model.Viewer) (map[string]bool, error) {
	sights, group := &s.KeptSights, string(access.VisibilityArgument(viewer))
	now, renewAfter := s.Clock().Now(), s.Rosters.Ttl
	sights.mu.Lock()
	sight := sights.groups[group]
	if sight == nil {
		sight = &groupSight{kept: &sightQuestion{}}
	}
	if sight.asking == nil && now.Sub(sight.kept.begun) >= renewAfter {
		for other, unused := range sights.groups {
			if unused.asking == nil && now.Sub(unused.kept.begun) >= 2*renewAfter {
				delete(sights.groups, other)
			}
		}
		if sights.groups == nil {
			sights.groups = map[string]*groupSight{}
		}
		sights.groups[group] = sight
		s.askSight(sight, slices.Clone(ids), viewer, now)
	}
	kept, asking := sight.kept, sight.asking
	sights.mu.Unlock()
	if now.Sub(kept.begun) < 2*renewAfter {
		return kept.seen, nil
	}
	defer AuthTimeOf(ctx).Span()()
	select {
	case <-asking.ended:
		return asking.seen, asking.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (s *Server) askSight(sight *groupSight, ids []string, viewer model.Viewer, now time.Time) {
	question := &sightQuestion{begun: now, ended: make(chan struct{})}
	sight.asking = question
	s.Detached.Begin(1)
	s.GoReadWorker(func() {
		defer s.Detached.Done()
		defer close(question.ended)
		ctx, cancel := s.Clock().WithTimeout(s.Lifetime, keptSightTimeout)
		defer cancel()
		question.seen, question.err = s.projectVisibleSessions(ctx, ids, viewer)
		if question.err != nil && s.Lifetime.Err() == nil {
			s.Log().WarnContext(ctx, "dispatch: cannot renew which agents a group of readers sees", apirefusal.LogFields(question.err)...)
		}
		s.KeptSights.mu.Lock()
		defer s.KeptSights.mu.Unlock()
		sight.asking = nil
		if question.err == nil {
			sight.kept = question
		}
	})
}
