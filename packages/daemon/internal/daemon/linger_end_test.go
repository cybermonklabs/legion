package daemon

import (
	"context"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/store"
)

func bringTreeCloseDue(t *testing.T, pool *store.Pool, root string, await func(what string, cond func() bool)) {
	t.Helper()
	ctx := context.Background()
	await("a tree_close_due row of "+root, func() bool {
		var queued int
		if err := pool.QueryRow(ctx, "select count(*) from outbox where issue = $1 and kind = 'tree_close_due'", root).Scan(&queued); err != nil {
			t.Fatalf("read the tree_close_due rows of %s: %v", root, err)
		}
		return queued > 0
	})
	if _, err := pool.Exec(ctx, "update outbox set next_at = now() where issue = $1 and kind = 'tree_close_due'", root); err != nil {
		t.Fatalf("bring the tree_close_due rows of %s due: %v", root, err)
	}
}
