//go:build testhooks

package issuestatetest

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/store"
)

func StaleAnchorQuote(t *testing.T, database *store.Store, comment string) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		update comments set anchor = jsonb_set(anchor, '{quote}', to_jsonb('stale'::text)) where id = $1
	`, comment); err != nil {
		t.Fatalf("stale the anchor of comment %s: %v", comment, err)
	}
}
