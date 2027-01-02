package core

import (
	"context"
	"fmt"
	"maps"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/access"
	"github.com/cybermonklabs/legion/dispatch/internal/asof"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
)

// ProjectVisibleSessions says which of the sessions ids viewer may be told of in what Dispatch stored (access.RosterSessionsSQL),
// as of now, also for a read of an earlier time.
func (s *Server) ProjectVisibleSessions(ctx context.Context, q store.Queryer, ids []string, viewer model.Viewer) (map[string]bool, error) {
	if access.SeesEveryRow(viewer) || len(ids) == 0 {
		seen := make(map[string]bool, len(ids))
		for _, id := range ids {
			seen[id] = true
		}
		return seen, nil
	}
	return askVisibleSessions(ctx, q, ids, viewer)
}

func askVisibleSessions(ctx context.Context, q store.Queryer, ids []string, viewer model.Viewer) (map[string]bool, error) {
	defer AuthTimeOf(ctx).Span()()
	seen, err := access.SeenSessions(asof.WithoutCut(ctx), q, ids, viewer)
	if err != nil {
		return nil, fmt.Errorf("read the sessions the caller sees: %w", err)
	}
	return seen, nil
}

func askVisibleSessionsIn(ctx context.Context, tx pgx.Tx, ids []string, viewer model.Viewer) (seen map[string]bool, err error) {
	err = pgx.BeginFunc(ctx, tx, func(savepoint pgx.Tx) error {
		seen, err = askVisibleSessions(ctx, savepoint, ids, viewer)
		return err
	})
	return seen, err
}

// ListenerVisibleSessions splits those of the sessions ids that viewer sees (ProjectVisibleSessions) by what it is told of them
// from the Envoy listener's answer. told are an open viewer's, and for any other viewer the agents that its person signed in to
// (access.SignedInSessions). named are the rest, which only a token of that person named: to the viewer they read as agents that
// do not run. The sign-ins are read last, so an agent that is named between the two reads is told of in neither order.
func (s *Server) ListenerVisibleSessions(ctx context.Context, q Queryer, ids []string, viewer model.Viewer) (told, named map[string]bool, err error) {
	if access.SeesEveryRow(viewer) || len(ids) == 0 {
		told, err = s.ProjectVisibleSessions(ctx, q, ids, viewer)
		return told, nil, err
	}
	return askListenerSessions(ctx, q, ids, viewer)
}

func askListenerSessions(ctx context.Context, q Queryer, ids []string, viewer model.Viewer) (told, named map[string]bool, err error) {
	told, err = askVisibleSessions(ctx, q, ids, viewer)
	if err != nil || viewer.Open {
		return told, nil, err
	}
	signedIn, err := access.SignedInSessions(asof.WithoutCut(ctx), q, slices.Collect(maps.Keys(told)), viewer)
	if err != nil {
		return nil, nil, fmt.Errorf("read which agents the caller signed in to: %w", err)
	}
	named = map[string]bool{}
	for id := range told {
		if !signedIn[id] {
			named[id] = true
			delete(told, id)
		}
	}
	return told, named, nil
}
