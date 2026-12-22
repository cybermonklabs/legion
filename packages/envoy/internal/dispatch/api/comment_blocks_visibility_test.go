package api

import (
	"context"
	"net/http"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// embeddingStateReads counts the batches a server sends that hold the read of a comment's blocks'
// embedding states (refs.QueueBlockEmbeddingStates), as each batch is sent, before any of its
// results is read: a stage a refusal ends reads no later result, so a trace of results alone would
// not see a statement the stage sent after the refusing one.
type embeddingStateReads struct {
	mu    sync.Mutex
	sql   string
	count int
}

func (reads *embeddingStateReads) take() int {
	reads.mu.Lock()
	defer reads.mu.Unlock()
	count := reads.count
	reads.count = 0
	return count
}

func (*embeddingStateReads) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}

func (*embeddingStateReads) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (reads *embeddingStateReads) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	reads.mu.Lock()
	defer reads.mu.Unlock()
	for _, queued := range data.Batch.QueuedQueries {
		if queued.SQL == reads.sql {
			reads.count++
		}
	}
	return ctx
}

func (*embeddingStateReads) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (*embeddingStateReads) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

// A comment's thread read with include=blocks sends the read of its blocks' embedding states, which
// names the comment, only once its node read has found the comment for the reader, as itemBlocks
// reads them only after refs.Node: carol's own read of a comment reserved for her sends it, and
// bob's read of the same comment, which its node read refuses, sends none.
func TestACommentsThreadReadSendsNoEmbeddingReadOfACommentItsReaderMayNotSee(t *testing.T) {
	t.Parallel()
	var probe pgx.Batch
	refs.QueueBlockEmbeddingStates(&probe, refs.ItemComment.WindowKind(), refs.ItemComment.WindowOwnerKey("x"), nil)
	reads := &embeddingStateReads{sql: probe.QueuedQueries[0].SQL}
	handler, database, _ := newTestServer(t, testServerOptions{tracer: reads})
	issue := createInteractionIssue(t, handler, "EMBV", "Reserved blocks", "# Spec\n\nA passage.\n")
	comment := seedAuthorOnlyComment(t, database, issue.Key, model.Actor{Kind: "user", ID: "carol"}, "A remark carol keeps.\n\nA second paragraph.")
	path := "/api/v2/comments/" + comment + "?include=blocks"

	reads.take()
	own := dispatchRequest(t, handler, http.MethodGet, path, nil, "carol")
	if own.Code != http.StatusOK {
		t.Fatalf("carol reads her own comment with its blocks: status=%d body=%s, want 200", own.Code, own.Body.String())
	}
	if sent := reads.take(); sent != 1 {
		t.Fatalf("carol's read of her own comment sent the embedding read %d times, want once, so bob's count below proves nothing", sent)
	}

	other := dispatchRequest(t, handler, http.MethodGet, path, nil, "bob")
	if other.Code == http.StatusOK {
		t.Fatalf("bob reads carol's reserved comment with its blocks: status=%d body=%s, want a refusal", other.Code, other.Body.String())
	}
	if sent := reads.take(); sent != 0 {
		t.Errorf("bob's read of carol's reserved comment (status %d) sent the read of its blocks' embedding states %d times, want none", other.Code, sent)
	}
}
