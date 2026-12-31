//go:build testhooks

package checkstest

import (
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
)

const PartRef = "legion/ACME-1-p1"

const WholeIssueRef = "legion/ACME-1"

func WriteBranchCheckHead(t *testing.T, rig apitest.HeadRuleRig, number int, branch, commit string, mergedAt *time.Time) {
	t.Helper()
	head := delivery.PullRequestHead{
		Repo: apitest.CiJobRepository, Number: number, HeadRef: branch, HeadSHA: commit, BaseRef: "main",
		IssueKey: &rig.Issue, AttributionSource: "title", AttributionComplete: true, State: "open",
		URL: fmt.Sprintf("https://github.com/%s/pull/%d", apitest.CiJobRepository, number),
	}
	if mergedAt != nil {
		head.State, head.MergedAt = "merged", mergedAt
	}
	if err := delivery.UpsertPullRequestHead(t.Context(), rig.Database.Pool, nil, head); err != nil {
		t.Fatalf("store %s head of PR #%d: %v", branch, number, err)
	}
}
