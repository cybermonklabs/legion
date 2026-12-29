//go:build testhooks

package apitest

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type sentStatements struct{ RoundTrips }

func (s *sentStatements) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return ctx
}

func (s *sentStatements) TraceBatchQuery(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchQueryData) {
	s.Record(ctx, data.SQL)
}

func ItemWindowIDs(t *testing.T, database *store.Store, kind refs.ItemKind, itemID string) []string {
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

func CommentBlockIDs(t *testing.T, database *store.Store, commentID string) []string {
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
