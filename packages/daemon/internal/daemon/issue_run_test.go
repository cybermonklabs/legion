package daemon

import (
	"context"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// The run a claim's launch is classed and stamped by (supervise.Deps.IssueRun) is the one a start
// of its role serves, read from the issue record: the tree's run for the tree root's architect,
// which the root's next change leaves, and the issue's own generation for every other role, a
// child's own architect among them; an issue the record does not hold has no run, so its claim's
// launch is no first start.
//
// Negative controls: issueRun answering the issue's generation for every role fails the root
// architect's row; one answering the tree's run for every architect fails the child architect's.
func TestTheIssueRunIsTheRunAStartOfTheClaimsRoleServes(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	root := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "LEGION-208",
		Project: "LEGION", Title: "a root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "00208"}
	readmitOutboxRoot(t, pool, records, root)
	// The root's next change raises its own generation and leaves its tree's run at 1.
	root.Generation = 2
	putOutboxIssue(t, pool, records, root)
	putOutboxIssue(t, pool, records, record.Issue{Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Tree: "LEGION-208", Parent: record.ParentOf("LEGION-208"), Project: "LEGION", Title: "a child", Phase: phase.Implementing, Generation: 3,
		Status: "in_progress", Rank: "00209"})
	issueRun := (&workflowRuntime{pool: pool, records: records}).issueRun

	for _, row := range []struct {
		name  string
		issue string
		role  claim.Role
		want  uint64
	}{
		{name: "the tree root's architect serves the tree's run", issue: "LEGION-208", role: claim.RoleArchitect, want: 1},
		{name: "a worker of the root serves the root's own generation", issue: "LEGION-208", role: claim.RoleImplementer, want: 2},
		{name: "a child's own architect serves the child's generation", issue: "LEGION-209", role: claim.RoleArchitect, want: 3},
		{name: "a worker of a child serves the child's generation", issue: "LEGION-209", role: claim.RoleTester, want: 3},
		{name: "an issue the record does not hold has no run", issue: "LEGION-404", role: claim.RoleImplementer, want: 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			got, err := issueRun(context.Background(), supervise.Claim{Tree: "LEGION-208", Issue: row.issue, Role: row.role})
			if err != nil {
				t.Fatalf("issueRun: %v", err)
			}
			if got != row.want {
				t.Fatalf("the run of %s's %s = %d, want %d", row.issue, row.role, got, row.want)
			}
		})
	}
}
