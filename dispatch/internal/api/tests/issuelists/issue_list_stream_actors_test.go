//go:build testhooks

package issuelists_test

import (
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/api"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/api/issues/lists"

	"github.com/cybermonklabs/legion/dispatch/internal/api/issues"
)

// A stream keeps the actors of its current block alone: each block decodes its rows' actors into a
// cache it empties first, so a stream of a whole project holds one block's actors at a time.
func TestAStreamRetainsOnlyItsCurrentBlocksActors(t *testing.T) {
	t.Parallel()
	trace := &testserver.SpeedTrace{}
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Tracer: trace})
	seedSmallStreamIssues(t, database, "ACTR", 6)
	if _, err := database.Pool.Exec(t.Context(), `
		update issues set created_by = jsonb_build_object('kind', 'user', 'id', key)
		where project_key = 'ACTR'`); err != nil {
		t.Fatal(err)
	}
	_, statement := listingRequest(t, handler, trace, "/api/v1/issues?project=ACTR")
	ctx, read, err := lists.ServerTakeIssueListReadForTest(&issues.Server{Server: served.Server}, t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer lists.IssueListReadReleaseForTest(read, ctx)
	if err := lists.IssueListReadBeginForTest(read, ctx, func(batch *pgx.Batch) {
		batch.Queue("declare "+lists.IssueStreamCursorForTest+" no scroll cursor for "+statement.Sql, statement.Arguments...)
	}); err != nil {
		t.Fatal(err)
	}
	setIssueStreamBlocks(served, 2, 2)
	setIssueStreamRun(served, 4)
	stream := *api.NewIssueStreamForTest(api.IssueStreamFieldsForTest{S: served, Reader: lists.NewIssueBlockForTest(false)})
	for block := range 3 {
		items, last, err := lists.IssueStreamNextForTest(&stream, t.Context(), read)
		if err != nil {
			t.Fatal(err)
		}
		if last || len(items) != 2 {
			t.Fatalf("block %d: last=%t items=%d, want 2 of a stream that goes on", block, last, len(items))
		}
		if len(lists.IssueBlockActorsForTest(lists.IssueStreamReaderForTest(&stream))) != 2 {
			t.Errorf("block %d retains %d actors, want only this block's 2", block, len(lists.IssueBlockActorsForTest(lists.IssueStreamReaderForTest(&stream))))
		}
		for _, item := range items {
			if item.CreatedBy == nil || item.CreatedBy.ID != item.Key {
				t.Errorf("%s: created_by=%+v, want its own key", item.Key, item.CreatedBy)
			}
		}
	}
	if items, last, err := lists.IssueStreamNextForTest(&stream, t.Context(), read); err != nil || !last || len(items) != 0 {
		t.Fatalf("empty block: last=%t items=%d err=%v", last, len(items), err)
	}
}

func TestAStreamRetainsNoValuesOfTheBlocksItHasRead(t *testing.T) {
	t.Parallel()
	trace := &testserver.SpeedTrace{}
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Tracer: trace})
	seedLongStreamIssues(t, database, "VALUES", lists.DefaultIssueStreamBlockSizeForTest+3*lists.IssueRunPartForTest)
	_, statement := listingRequest(t, handler, trace, "/api/v1/issues?project=VALUES")
	ctx, read, err := lists.ServerTakeIssueListReadForTest(&issues.Server{Server: served.Server}, t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer lists.IssueListReadReleaseForTest(read, ctx)
	if err := lists.IssueListReadBeginForTest(read, ctx, func(batch *pgx.Batch) {
		batch.Queue("declare "+lists.IssueStreamCursorForTest+" no scroll cursor for "+statement.Sql, statement.Arguments...)
	}); err != nil {
		t.Fatal(err)
	}
	stream := *api.NewIssueStreamForTest(api.IssueStreamFieldsForTest{S: served, Reader: lists.NewIssueBlockForTest(false)})
	ended, waiting := 0, 0
	for last := false; !last; {
		if _, last, err = lists.IssueStreamNextForTest(&stream, t.Context(), read); err != nil {
			t.Fatal(err)
		}
		for part := range lists.IssueRunPartsForTest(lists.IssueStreamKeyedForTest(&stream)) {
			held := len(lists.IssueFactRowsRowsForTest(&lists.IssueRunPartsForTest(lists.IssueStreamKeyedForTest(&stream))[part][lists.IssueFactResolvedForTest]))
			switch {
			case part < (lists.IssueStreamReadForTest(&stream)+1)/lists.IssueRunPartForTest:
				ended++
				if held > 0 {
					t.Errorf("after %d issues of a run, the stream holds the values of %d issues of part %d, all of them read", lists.IssueStreamReadForTest(&stream), held, part)
				}
			case held > 0:
				waiting++
			}
		}
	}
	if ended == 0 || waiting == 0 {
		t.Fatalf("the stream ended %d parts of its runs and held %d to come, want some of each", ended, waiting)
	}
}
