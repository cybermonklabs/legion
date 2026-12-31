package admit

import (
	"io"
	"log/slog"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func TestNativeVerifiedRootWaitsForTheStoredReopenRatherThanItsRosterRow(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
	const root = "LEGION-CLOSED"
	putIssue(t, pool, record.Issue{
		Key: root, Tree: root, Project: testProject, Title: "verified", Rank: "A", HandedOver: true,
		Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Phase: phase.Done, Generation: 3, Status: "done", DispatchStatus: "done",
		LastDispatchSeq: 15, ClosedOnChecksAt: new(fixedNow),
	})
	confirmNeverMerged(t, pool, root)

	reconcileWithPosition(t, pool, admission, []dispatch.IssueSummary{
		{Key: root, ResolvedRepo: "acme/widgets", Title: "unrelated later edit", Status: "todo", Rank: "B", HandedOver: true, LastSeq: 20},
	}, 10, 10, true)

	got := issue(t, pool, root)
	if got.Phase != phase.Done || got.Status != "done" || got.DispatchStatus != "done" || got.Generation != 3 || got.LastDispatchSeq != 15 {
		t.Fatalf("a listing consumed the verified close before its actual reopen was applied: %+v", got)
	}
	assertSlots(t, pool, nil)
}
