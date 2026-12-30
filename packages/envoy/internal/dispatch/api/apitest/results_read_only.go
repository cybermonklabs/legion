//go:build testhooks

package apitest

import (
	"context"
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	ParityDefaultBranchCheck = ":::check{#d1 when=\"default_branch\"}\nThe trunk carries the commit.\n:::\n"
	ParityParentRepo         = "acme-upstream/widgets"
)

func ParityStored(t *testing.T, database *store.Store) string {
	t.Helper()
	var stored string
	if err := database.Pool.QueryRow(context.Background(), `
		select coalesce(string_agg(row, E'\n' order by row), '')
		from (
			select 'pull request head ' || to_jsonb(head)::text as row from pull_request_heads head
			union all
			select 'branch answer ' || to_jsonb(answer)::text from branch_commits answer
			union all
			select 'commit history answer ' || to_jsonb(answer)::text from commit_holds answer
			union all
			select 'commit pull read ' || to_jsonb(answer)::text from commit_pull_reads answer
			union all
			select count(*)::text || ' events' from events
		) held
	`).Scan(&stored); err != nil {
		t.Fatalf("read the stored rows: %v", err)
	}
	return stored
}

func ParityParentPull(number int, head, issueKey string) string {
	const repo = "acme/widgets"
	baseID, pullID := TestPullIDs(ParityParentRepo, number)
	return fmt.Sprintf(`[{"id":%d,"number":%d,"title":"Fix the popup","body":"","html_url":"https://github.com/%s/pull/%d",
		"state":"open","merged":false,"updated_at":"2026-12-10T05:13:17Z",
		"head":{"ref":%q,"sha":%q,"repo":{"id":%d,"full_name":%q}},"base":{"ref":"main","repo":{"id":%d,"full_name":%q}}}]`,
		pullID, number, ParityParentRepo, number, issueKey+"-fix", head, TestRepositoryIDOf(repo), repo, baseID, ParityParentRepo)
}
