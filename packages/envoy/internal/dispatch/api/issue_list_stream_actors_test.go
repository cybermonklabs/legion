package api

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

// A stream keeps the actors of its current block alone: each fetch decodes its rows' actors into a
// cache it empties first, so a stream of a whole project holds one block's actors at a time. The
// test reads the stream's own type, which only a tree with the stream holds, so it stands in a file
// of its own: c-stream's run compiles the stream's tests against the base with a shim of
// issue_list_stream_seams_test.go and every file of the tests it runs, and none of those may name
// it.
func TestAStreamRetainsOnlyItsCurrentBlocksActors(t *testing.T) {
	t.Parallel()
	trace := &speedTrace{}
	handler, database, _, _ := newRegisteredTestServer(t, testServerOptions{tracer: trace})
	seedSmallStreamIssues(t, database, "ACTR", 6)
	if _, err := database.Pool.Exec(t.Context(), `
		update issues set created_by = jsonb_build_object('kind', 'user', 'id', key)
		where project_key = 'ACTR'`); err != nil {
		t.Fatal(err)
	}
	_, statement := listingRequest(t, handler, trace, "/api/v1/issues?project=ACTR")
	tx, err := database.Pool.BeginTx(t.Context(), pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(t.Context(), "declare actors_cursor no scroll cursor for "+statement.sql, statement.arguments...); err != nil {
		t.Fatal(err)
	}
	stream := issueStream{
		blockSize: 2,
		issues:    make([]displaymodel.IssueSummary, 0, 2),
		actors:    make(actorDecodeCache),
	}
	stream.targets = stream.row.targets()
	for block := range 3 {
		items, fetched, err := stream.fetch(t.Context(), tx, "fetch forward 2 from actors_cursor")
		if err != nil {
			t.Fatal(err)
		}
		if fetched != 2 || len(items) != 2 {
			t.Fatalf("block %d: fetched=%d items=%d, want 2 each", block, fetched, len(items))
		}
		if len(stream.actors) != 2 {
			t.Errorf("block %d retains %d actors, want only this block's 2", block, len(stream.actors))
		}
		for _, item := range items {
			if item.CreatedBy == nil || item.CreatedBy.ID != item.Key {
				t.Errorf("%s: created_by=%+v, want its own key", item.Key, item.CreatedBy)
			}
		}
	}
	if items, fetched, err := stream.fetch(t.Context(), tx, "fetch forward 2 from actors_cursor"); err != nil || fetched != 0 || len(items) != 0 || len(stream.actors) != 0 {
		t.Fatalf("empty block: fetched=%d items=%d actors=%d err=%v", fetched, len(items), len(stream.actors), err)
	}
}
