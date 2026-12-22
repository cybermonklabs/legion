package daemon

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

func TestAKeyedAgentsLookTaskEndsOnItsClaimWhenItsIssueRunsAgain(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 11, 27, 10, 0, 0, 0, time.UTC)
	r := newLookEndsRig(t, base)
	r.seedChildCheckOf(base.Add(-time.Hour), 0)
	child := *readIssue(t, r.pool, lookEndsChild)
	child.Phase = phase.Testing
	putOutboxIssue(t, r.pool, r.records, child)
	child.Phase = phase.Done
	putOutboxIssue(t, r.pool, r.records, child)
	worker := mustClaimToken(t, lookEndsChild, claim.RoleImplementer)
	seedStepWorker(t, r.pool, lookEndsChild, claim.RoleTester, worker)
	confirmOutboxNeverMerged(t, r.pool, lookEndsChild)

	r.apply("child-runs-again", intake.DispatchIssue{Key: lookEndsChild, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated",
		Status: "todo", Title: "child", Parent: lookEndsRoot, Rank: "V"})
	rows := outboxClaimRequests(t, r.pool, lookEndsChild, "retire_look")
	if len(rows) != 1 {
		t.Fatalf("re-entry queued %d retire_look rows, want one", len(rows))
	}
	assertClaimTarget(t, lookEndsChild, rows[0], worker, worker)
}
