package access

import (
	"context"
	"log/slog"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (s *Server) recordProjectRepository(ctx context.Context, repo *string) {
	if repo == nil || s.Deps.GitHub == nil {
		return
	}
	if err := delivery.RecordProjectRepository(ctx, s.Deps.Store.Pool, s.Deps.Events, s.Deps.GitHub, *repo); err != nil {
		slog.Warn("dispatch: read a project's default repository from GitHub", append([]any{"repo", *repo}, apirefusal.LogFields(err)...)...)
	}
}

func (s *Server) writeProjectDefaultRepository(ctx context.Context, tx pgx.Tx, actor model.Actor, key string, repo *string) (*model.Event, error) {
	if err := store.LockOwner(ctx, tx, store.ProjectOwner(key)); err != nil {
		return nil, err
	}
	written, err := tx.Exec(ctx, `
		update projects set default_repo = $2
		where key = $1 and default_repo is distinct from $2
	`, key, repo)
	if err != nil {
		return nil, err
	}
	if written.RowsAffected() == 0 {
		return nil, nil
	}
	project, err := s.LoadProject(ctx, tx, key)
	if err != nil {
		return nil, err
	}
	event, err := s.AppendEvent(ctx, tx, model.ProjectUpdated.New(model.Event{ProjectKey: &project.Key}, actor, model.ProjectUpdatedEventPayload{Project: project}))
	if err != nil {
		return nil, err
	}
	return &event, nil
}
