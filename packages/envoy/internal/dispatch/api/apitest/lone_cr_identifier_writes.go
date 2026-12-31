//go:build testhooks

package apitest

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func StoredText(t *testing.T, database *store.Store, what, query string, args ...any) string {
	t.Helper()
	var text string
	if err := database.Pool.QueryRow(t.Context(), query, args...).Scan(&text); err != nil {
		t.Fatalf("read %s: %v", what, err)
	}
	return text
}
