package api

import (
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// A stream keeps the actors of its current block alone: each block decodes its rows' actors into a
// cache it empties first, so a stream of a whole project holds one block's actors at a time. The
// test reads the stream's own type, which only a tree with the stream holds, so it stands in a file
// of its own: c-stream's run compiles the stream's tests against the base with a shim of
// issue_list_stream_seams_test.go and every file of the tests it runs, and none of those may name
// it.
func TestAStreamRetainsOnlyItsCurrentBlocksActors(t *testing.T) {
	t.Parallel()
	trace := &speedTrace{}
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{tracer: trace})
	seedSmallStreamIssues(t, database, "ACTR", 6)
	if _, err := database.Pool.Exec(t.Context(), `
		update issues set created_by = jsonb_build_object('kind', 'user', 'id', key)
		where project_key = 'ACTR'`); err != nil {
		t.Fatal(err)
	}
	_, statement := listingRequest(t, handler, trace, "/api/v1/issues?project=ACTR")
	ctx, read, err := served.deps.Store.Pool.TakeBatchedRead(asRequest(served))
	if err != nil {
		t.Fatal(err)
	}
	defer read.Release(ctx)
	if err := read.Begin(ctx, func(batch *pgx.Batch) {
		store.QueueExec(batch, "declare the cursor", "declare "+issueStreamCursor+" no scroll cursor for "+statement.sql, statement.arguments...)
	}); err != nil {
		t.Fatal(err)
	}
	setIssueStreamBlocks(served, 2, 2)
	setIssueStreamRun(served, 4)
	stream := issueStream{s: served, reader: newIssueBlock(false)}
	for block := range 3 {
		items, last, err := stream.next(ctx, read)
		if err != nil {
			t.Fatal(err)
		}
		if last || len(items) != 2 {
			t.Fatalf("block %d: last=%t items=%d, want 2 of a stream that goes on", block, last, len(items))
		}
		if len(stream.reader.actors) != 2 {
			t.Errorf("block %d retains %d actors, want only this block's 2", block, len(stream.reader.actors))
		}
		for _, item := range items {
			if item.CreatedBy == nil || item.CreatedBy.ID != item.Key {
				t.Errorf("%s: created_by=%+v, want its own key", item.Key, item.CreatedBy)
			}
		}
	}
	if items, last, err := stream.next(ctx, read); err != nil || !last || len(items) != 0 {
		t.Fatalf("empty block: last=%t items=%d err=%v", last, len(items), err)
	}
}
