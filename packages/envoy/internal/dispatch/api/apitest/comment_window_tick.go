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

func ItemWindowIDs(t *testing.T, database *store.Store, kind refs.ItemKind, itemID string) []string {
	t.Helper()
	ownerKey := kind.WindowOwnerKey(itemID)
	rows, err := database.Pool.Query(context.Background(), `
		select id from embeddings e full join embedding_queue q using (kind, id)
		where kind = $1 and split_part(id, '#', 1) = $2 order by id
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
