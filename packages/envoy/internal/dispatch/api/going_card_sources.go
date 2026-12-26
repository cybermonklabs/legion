package api

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const shortCardSources = `select kind, item_id from going_request_sources where request_id = $1::uuid
  union select data->>'kind', data->>'id'
  from going_events where request_id = $1::uuid and name = $2
  union select 'comment', comment_id::text from going_request_posts
    where request_id = $1::uuid and comment_id is not null
  union select 'message', message_id::text from going_request_posts
    where request_id = $1::uuid and message_id is not null`

func (s *server) canReplayShortCard(ctx context.Context, id string, reader model.Actor) (bool, error) {
	viewer, err := s.viewerOf(ctx, reader)
	if err != nil {
		return false, err
	}
	ctx = store.WithViewer(ctx, store.Viewer{
		Sees: viewer.Sees, Person: viewer.Person, Session: viewer.Session,
		HeldTo: viewer.HeldTo, Open: viewer.Open,
	})
	var held bool
	if err := s.deps.Store.Pool.QueryRow(ctx, `select true from going_requests where id = $1::uuid`, id).Scan(&held); err != nil {
		if unaddressed(err) {
			return false, nil
		}
		return false, err
	}
	rows, err := s.deps.Store.Pool.Query(ctx, shortCardSources, id, contracts.GoingEventItem)
	if err != nil {
		return false, err
	}
	type source struct{ kind, id *string }
	sources, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (source, error) {
		var item source
		err := row.Scan(&item.kind, &item.id)
		return item, err
	})
	if err != nil || len(sources) == 0 {
		return err == nil, err
	}
	argument := access.VisibilityArgument(viewer)
	batch := &pgx.Batch{}
	visible := true
	for _, item := range sources {
		if item.kind == nil || item.id == nil {
			return false, nil
		}
		var statement string
		switch *item.kind {
		case "issue":
			statement = sightIssueStatement
		case "document":
			statement = sightArtifactStatement
		case "ask":
			statement = sightAskStatement
		case "comment":
			statement = sightCommentStatement
		case "message":
			statement = sightMessageStatement
		default:
			return false, nil
		}
		batch.Queue(statement, *item.id, argument).QueryRow(func(row pgx.Row) error {
			var sees bool
			if err := row.Scan(&sees); err != nil && !unaddressed(err) {
				return err
			}
			visible = visible && sees
			return nil
		})
	}
	if err := s.deps.Store.Pool.SendBatch(ctx, batch).Close(); err != nil {
		return false, err
	}
	return visible, nil
}
