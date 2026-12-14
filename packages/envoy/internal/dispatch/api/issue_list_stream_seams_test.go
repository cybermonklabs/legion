package api

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// The stream's test seams: each sets a field that no server a deployment builds sets. The block
// size is the one a test makes small so that a short list spans several blocks; the bound and the
// statement timeout are made short so that a stream ends at them; buffered sends the request down
// the buffered read, the path a read at a cut keeps, as the control of a test that compares the
// stream with it; and the hold runs before each fetch inside the stream's transaction, so a test
// can stop the stream there, end its backend, or run a statement under the transaction's own
// limits. They answer true: a tree of the base commit takes a file of the same name in place of
// this one whose functions set nothing and answer false, since that commit has no stream.

func setIssueStreamBlockSize(served *server, blockSize int) bool {
	served.issueStreamBlockSize = blockSize
	return true
}

func setIssueStreamBound(served *server, bound time.Duration) bool {
	served.deps.IssueStreamBound = bound
	return true
}

func setIssueStreamStatementTimeout(served *server, timeout time.Duration) bool {
	served.issueStreamStatementTimeout = timeout
	return true
}

func setIssueStreamBuffered(served *server, buffered bool) bool {
	served.issueStreamBuffered = buffered
	return true
}

func setIssueStreamBeforeFetch(served *server, hook func(ctx context.Context, fetch int, tx pgx.Tx) error) bool {
	served.issueStreamBeforeFetch = hook
	return true
}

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
		issues:    make([]model.IssueSummary, 0, 2),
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
