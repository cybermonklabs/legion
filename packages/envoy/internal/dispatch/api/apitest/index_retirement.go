//go:build testhooks

package apitest

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func RetiredGraphStands(t *testing.T, database *store.Store) bool {
	t.Helper()
	var stands bool
	if err := database.Pool.QueryRow(context.Background(), `select exists (select from pg_index
		where indexrelid = to_regclass('public.embeddings_cosine') and indrelid = 'public.embeddings'::regclass)`).Scan(&stands); err != nil {
		t.Fatalf("read whether embeddings_cosine stands: %v", err)
	}
	return stands
}
