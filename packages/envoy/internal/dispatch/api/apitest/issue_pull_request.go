//go:build testhooks

package apitest

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type PullRequestHead struct {
	Repo     string
	Number   int
	State    string
	Issue    string
	Url      string
	EventAt  *time.Time
	MergedAt *time.Time
}

func WritePullRequestHeads(t *testing.T, database *store.Store, heads ...PullRequestHead) {
	t.Helper()
	for _, head := range heads {
		var attributed *string
		if head.Issue != "" {
			attributed = &head.Issue
		}
		if _, err := database.Pool.Exec(context.Background(), `
			insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, url, event_at, merged_at,
				attribution_whole_read_at)
			values ($1, $2, $3, 'legion/work', 'main', $4, $5, $6, $7, $8, clock_timestamp())
		`, head.Repo, head.Number, fmt.Sprintf("%040d", head.Number), head.State, attributed, head.Url, head.EventAt, head.MergedAt); err != nil {
			t.Fatalf("store the head of %s#%d: %v", head.Repo, head.Number, err)
		}
	}
}
