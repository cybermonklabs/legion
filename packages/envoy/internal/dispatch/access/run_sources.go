package access

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var runSources = `select kind, item_id from going_request_sources
	where request_id = ` + store.CanonicalUUID("$1::text") + `
	union select data->>'kind', data->>'id' from going_events
	where request_id = ` + store.CanonicalUUID("$1::text") + ` and name = $2
	union select 'comment', comment_id::text from going_request_posts
	where request_id = ` + store.CanonicalUUID("$1::text") + ` and comment_id is not null
	union select 'message', message_id::text from going_request_posts
	where request_id = ` + store.CanonicalUUID("$1::text") + ` and message_id is not null`

// RunSourcesSeen reports whether who may read every item that the command bar's run gave its
// model or cited: the items the run recorded before its first model call, the items its events
// cite, and the comments and messages it read. A run with no such item is seen.
func RunSourcesSeen(ctx context.Context, q store.Queryer, run string, who model.Actor) (bool, error) {
	rows, err := q.Query(ctx, runSources, run, contracts.GoingEventItem)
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
	items := make([]Item, 0, len(sources))
	for _, item := range sources {
		if item.kind == nil || item.id == nil {
			return false, nil
		}
		items = append(items, Item{Kind: *item.kind, ID: *item.id})
	}
	viewer, err := Resolve(ctx, q, who)
	if err != nil {
		return false, err
	}
	return SeesItems(ctx, q, viewer, items)
}
