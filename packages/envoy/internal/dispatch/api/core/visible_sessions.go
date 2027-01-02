package core

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ProjectVisibleSessions says which of the sessions ids viewer sees now, by the rule of the list of agents (access.RosterSessionsSQL),
// also for a read of an earlier time.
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
