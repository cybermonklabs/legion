//go:build testhooks

package apitest

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func CountMessages(t *testing.T, database *store.Store) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from comments`).Scan(&count); err != nil {
		t.Fatalf("count posts: %v", err)
	}
	return count
}
