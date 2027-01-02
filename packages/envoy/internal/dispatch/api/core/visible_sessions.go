package core

import (
	"context"
	"fmt"
	"maps"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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

// ListenerVisibleSessions says of which of the sessions ids viewer is told what the Envoy listener answers. For an open viewer
// these are the ones that it sees (ProjectVisibleSessions). For any other viewer they are the agents among those that its person
// signed in to (access.SignedInSessions), since a token of that person only names its agent. The sign-ins are read last, so
// viewer is not told of an agent that is named between the two reads.
func (s *Server) ListenerVisibleSessions(ctx context.Context, q Queryer, ids []string, viewer model.Viewer) (map[string]bool, error) {
	if access.SeesEveryRow(viewer) || len(ids) == 0 {
		return s.ProjectVisibleSessions(ctx, q, ids, viewer)
	}
	return askListenerSessions(ctx, q, ids, viewer)
}

func askListenerSessions(ctx context.Context, q Queryer, ids []string, viewer model.Viewer) (map[string]bool, error) {
	seen, err := askVisibleSessions(ctx, q, ids, viewer)
	if err != nil || viewer.Open {
		return seen, err
	}
	told, err := access.SignedInSessions(asof.WithoutCut(ctx), q, slices.Collect(maps.Keys(seen)), viewer)
	if err != nil {
		return nil, fmt.Errorf("read which agents the caller signed in to: %w", err)
	}
	return told, nil
}
