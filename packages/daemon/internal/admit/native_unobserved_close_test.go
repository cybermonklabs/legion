package admit

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func TestNativeVerifyingRootCannotReadmitFromAnUnprovedTodoListing(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := quiet(t, 1)
	const root = "LEGION-895"
	putIssue(t, pool, record.Issue{
		Key: root, Tree: root, Project: testProject, Title: "verifying", Rank: "A", HandedOver: true,
		Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Phase: phase.Verifying,
		OwnState: record.IssueVerifying, Generation: 3, Status: "in_progress", DispatchStatus: "in_progress", LastDispatchSeq: 14,
	})

	reconcileWithPosition(t, pool, admission, []dispatch.IssueSummary{
		{Key: root, ResolvedRepo: "acme/widgets", Title: "newer listing", Status: "todo", Rank: "B", HandedOver: true, LastSeq: 19},
	}, 10, 10, true)

	got := issue(t, pool, root)
	if got.Phase != phase.Verifying || got.Status != "in_progress" || got.Generation != 3 || got.LastDispatchSeq != 14 {
		t.Fatalf("the roster overtook the issue history for the verifying root: %+v", got)
	}
	assertSlots(t, pool, nil)
}
