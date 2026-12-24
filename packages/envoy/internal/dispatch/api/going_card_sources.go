package api

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// shortCardSources is every item the run gave its model (recordGoingSources), which holds each item
// a citation names. A run an older build answered recorded none; its citations and posts name what
// can be named of it.
const shortCardSources = `select kind, item_id from going_request_sources where request_id = $1::uuid
  union select data->>'kind', data->>'id'
  from going_events where request_id = $1::uuid and name = $2
  union select 'comment', comment_id::text from going_request_posts
    where request_id = $1::uuid and comment_id is not null
  union select 'message', message_id::text from going_request_posts
    where request_id = $1::uuid and message_id is not null`

// Use the same statement as the read route for each source. Check the whole stored answer, not
// just the frames after Last-Event-ID, on every read: prose and titles can both reveal a source's
// private text, and the prose can name an item before, or without, a citation of it.
func (s *server) canReplayShortCard(ctx context.Context, id string, reader model.Actor) (bool, error) {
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
	viewer, err := access.Resolve(ctx, s.deps.Store.Pool, reader)
	if err != nil {
		return false, err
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
