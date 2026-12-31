//go:build testhooks

package apitest

import (
	"context"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func StoreHead(t *testing.T, database *store.Store, repo string, number int, sha, state, issue string, at time.Time) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, event_at, checked_at)
		values ($1, $2, $3, 'legion/work', 'main', $4, nullif($5, ''), $6, $6)`, repo, number, sha, state, issue, at); err != nil {
		t.Fatalf("store the head of %s#%d: %v", repo, number, err)
	}
}
