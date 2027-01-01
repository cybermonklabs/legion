//go:build testhooks

package apitest

import (
	"context"
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func LinkPullRequests(t *testing.T, handler http.Handler, issue string, urls ...string) {
	t.Helper()
	links := make([]map[string]string, 0, len(urls))
	for _, url := range urls {
		links = append(links, map[string]string{"url": url})
	}
	ChangeIssue(t, handler, issue, map[string]any{"external_links": links}, "alice")
}

func StoredCommitRepo(t *testing.T, database *store.Store, result displaymodel.CheckResult) *string {
	t.Helper()
	var repo *string
	if err := database.Pool.QueryRow(context.Background(),
		`select commit_repo from check_results where id = $1::uuid`, result.ID).Scan(&repo); err != nil {
		t.Fatalf("read the repository stored with result %s: %v", result.ID, err)
	}
	return repo
}
