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
			insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, url, event_at, merged_at)
			values ($1, $2, $3, 'legion/work', 'main', $4, $5, $6, $7, $8)
		`, head.Repo, head.Number, fmt.Sprintf("%040d", head.Number), head.State, attributed, head.Url, head.EventAt, head.MergedAt); err != nil {
			t.Fatalf("store the head of %s#%d: %v", head.Repo, head.Number, err)
		}
	}
}

func StorePullRequestWords(t *testing.T, database *store.Store, repo string, number int, attributed string, named ...string) {
	t.Helper()
	branch := []string{}
	if attributed != "" {
		branch = []string{attributed}
	}
	SeedExec(t, database, "store a pull request's words", `insert into delivery_pull_requests (repo, number, title, url, author, issue_key,
			attribution_title_keys, attribution_cited_issues, attribution_branch_keys, attribution_commit_keys,
			attribution_body_trailer_keys, attribution_commit_trailer_keys, attribution_title_only_keys, attribution_head_repo)
		values ($1, $2, 'Work', $3, 'octocat', nullif($4, ''), '{}', '{}', $5, $6, '{}', '{}', '{}', $1)`,
		repo, number, fmt.Sprintf("https://github.com/%s/pull/%d", repo, number), attributed, branch, append([]string{}, named...))
}
