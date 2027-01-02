//go:build testhooks

package artifacts_test

import (
	"context"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/store"
)

func askPartChangedAt(t *testing.T, database *store.Store, askID, blockID string) time.Time {
	t.Helper()
	var changed time.Time
	if err := database.Pool.QueryRow(context.Background(), `
		select changed_at from ask_blocks where ask_id = $1::uuid and block_id = $2
	`, askID, blockID).Scan(&changed); err != nil {
		t.Fatalf("read the change time of %s of ask %s: %v", blockID, askID, err)
	}
	return changed.UTC()
}
