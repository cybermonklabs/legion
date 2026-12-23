package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// A comment's write records its blocks, and the windows of those blocks are the block-index tick's
// window arm's to write, in a transaction of its own (refs.queueRecordIndexed, docs.windowItem,
// INFRA-988). One pass of the reconciliation writes them, and once the embed queue has run every
// block of the comment is embedded - the comment is found by meaning search one tick after it is
// written.
func TestACommentLeavesItsWindowsToTheBlockIndexTick(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{settle: time.Hour})
	ctx := context.Background()
	issue := createInteractionIssue(t, handler, "CWIN", "Window the comment", "A spec")
	comment := createThreadComment(t, handler, issue.Key, map[string]any{
		"body": "The first paragraph.\n\nThe second paragraph.",
	}, "alice")

	ownerKey := refs.ItemComment.WindowOwnerKey(comment.ID)
	// Its blocks are indexed, so it is this arm's to window and not the block arm's to index.
	blocks := commentBlockIDs(t, database, comment.ID)
	if len(blocks) != 2 {
		t.Fatalf("the write of comment %s indexed the blocks %v, want its two paragraphs", comment.ID, blocks)
	}

	_, err := deps.Docs.(*docs.Service).ReconcileBlockIndex(ctx, docs.BlockIndexCursors{}, nil)
	if err != nil {
		t.Fatalf("one pass of the block-index reconciliation: %v", err)
	}

	processAllPending(t, database, &fakeEmbedder{})
	states, err := refs.BlockEmbeddingStates(ctx, database.Pool, refs.ItemComment.WindowKind(), ownerKey)
	if err != nil {
		t.Fatalf("read where meaning search stands on the blocks of comment %s: %v", comment.ID, err)
	}
	for _, block := range blocks {
		if states[block] != model.BlockEmbedded {
			t.Fatalf("block %s of comment %s is %q, want %q once the tick has windowed it and the queue has run",
				block, comment.ID, states[block], model.BlockEmbedded)
		}
	}
}

// countedRequest sends one write through the handler on a request the traced pool counts
// (countedRead, issue_read_batch_test.go) and answers what the route returned: path is the
// route, payload the JSON body it is sent, and subject names the write in a failure. Every
// route this is used for answers 201, so any other status is a request the caller did not mean
// to make.
func countedRequest[T any](t *testing.T, handler http.Handler, subject, path string, payload any) T {
	t.Helper()
	body, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("encode %s: %v", subject, err)
	}
	ctx := context.WithValue(context.Background(), countedRead{}, true)
	request := httptest.NewRequestWithContext(ctx, http.MethodPost, path, bytes.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Dispatch-User", "alice")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusCreated {
		t.Fatalf("%s: status=%d body=%s", subject, response.Code, response.Body.String())
	}
	return decodeBody[T](t, response)
}

// sentStatements records every statement a counted request sends, the statements inside a
// pipelined batch included: roundTrips counts a batch as one round trip and never names what it
// holds (issue_read_batch_test.go), and a write hidden in one would be a write a test must see.
// It is that counter with its two batch calls answered otherwise: the batch itself is no
// statement, and each statement inside it is one. take, record and what a request runs outside
// a batch are the counter's own.
type sentStatements struct{ roundTrips }

func (s *sentStatements) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return ctx
}

func (s *sentStatements) TraceBatchQuery(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchQueryData) {
	s.record(ctx, data.SQL)
}

// itemWindowIDs is the id suffix of each embedding window the item holds, in id order.
func itemWindowIDs(t *testing.T, database *store.Store, kind refs.ItemKind, itemID string) []string {
	t.Helper()
	ownerKey := kind.WindowOwnerKey(itemID)
	rows, err := database.Pool.Query(context.Background(), `
		select id from embeddings where kind = $1 and split_part(id, '#', 1) = $2 order by id
	`, kind.WindowKind(), ownerKey)
	if err != nil {
		t.Fatalf("read the windows of %s %s: %v", kind, itemID, err)
	}
	windows, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the windows of %s %s: %v", kind, itemID, err)
	}
	for index, id := range windows {
		windows[index] = strings.TrimPrefix(id, ownerKey+"#")
	}
	return windows
}

// commentBlockIDs is the block id of each current block the index holds for the comment, in
// body order.
func commentBlockIDs(t *testing.T, database *store.Store, commentID string) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select block_id from comment_blocks where comment_id = $1 and position is not null order by position
	`, commentID)
	if err != nil {
		t.Fatalf("read the blocks of comment %s: %v", commentID, err)
	}
	blocks, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the blocks of comment %s: %v", commentID, err)
	}
	return blocks
}
