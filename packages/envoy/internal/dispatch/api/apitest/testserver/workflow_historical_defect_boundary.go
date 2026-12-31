//go:build testhooks

package testserver

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
)

func RecordHistoricalDefectTestDelivery(t *testing.T, f TaskSettlementFixture, head string) {
	t.Helper()
	apitest.SeedExec(t, f.Database, "the default branch of the delivered pull",
		`insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		 values ($1, 'main', $2, '{}', now()) on conflict (repo) do nothing`, apitest.SettlementRepo, apitest.TaskWorkflowHead)
	apitest.WriteKnownMergeOnBase(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull, head, f.Issue.Key, "main", apitest.MergeCommit)
	apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull)
	apitest.SeedExec(t, f.Database, "the pull's complete issue attribution",
		`update pull_request_heads set attribution_complete = true where repo = $1 and number = $2`, apitest.SettlementRepo, apitest.SettlementPull)
}
