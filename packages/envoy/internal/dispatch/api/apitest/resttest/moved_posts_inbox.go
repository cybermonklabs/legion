//go:build testhooks

package resttest

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func ExecAll(t *testing.T, database *store.Store, what string, statements ...[]any) {
	t.Helper()
	for _, statement := range statements {
		if _, err := database.Pool.Exec(context.Background(), statement[0].(string), statement[1:]...); err != nil {
			t.Fatalf("%s: %s: %v", what, statement[0], err)
		}
	}
}
