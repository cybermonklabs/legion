//go:build testhooks

package apitest

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// RetiredGraphStands tells whether a partition of meaning_vectors has the one graph of every kind that the graphs of
// each kind replaced.
func RetiredGraphStands(t testing.TB, database *store.Store) bool {
	t.Helper()
	var stands bool
	if err := database.Pool.QueryRow(context.Background(), `select exists (select from pg_class
		where relkind = 'i' and relnamespace = 'public'::regnamespace and relname ~ ('^meaning_vectors_p_[a-z][a-z0-9]{1,9}' || $1 || '$'))`,
		store.MeaningVectorGraphSuffix).Scan(&stands); err != nil {
		t.Fatalf("read whether a partition of meaning_vectors has the retired graph: %v", err)
	}
	return stands
}
