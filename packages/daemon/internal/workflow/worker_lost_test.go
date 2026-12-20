package workflow

import (
	"context"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A phase worker's failed claim is taken by the workflow core (its worker_lost event, INFRA-3570 S6),
// once per attempt of the claim: a report again of the same attempt's failure (the same start row,
// as the boot's replay of a failure carries) changes nothing and tells no one, while the failure of
// the next attempt is told again. Each report is a fact of its own id, as two deliveries are.
func TestARepeatReportOfOneFailedAttemptTellsNoOneAgain(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U"}, phase.Implementing)
	engine := testEngine(config.DesignGateRootIssues, nil)
	fail := func(id string, startRow int64) {
		t.Helper()
		if _, err := intake.ApplyFact(context.Background(), countedFixturePool(pool), "supervise", id,
			intake.ClaimFailed{Issue: "LEGION-208", Role: claim.RoleImplementer, Reason: budgetRanOut, StartRow: startRow},
			engine, admissionStub{}); err != nil {
			t.Fatalf("ApplyFact the implementer's failed claim %s: %v", id, err)
		}
	}
	fail("implementer-failed", 41)
	if got := len(noticesOfKind(t, pool, "LEGION-208", "worker-died")); got != 1 {
		t.Fatalf("the first failure told %d worker-died notices, want one", got)
	}
	fail("implementer-failed-replayed", 41)
	if got := len(noticesOfKind(t, pool, "LEGION-208", "worker-died")); got != 1 {
		t.Fatalf("a report again of the same attempt's failure left %d worker-died notices, want still one", got)
	}
	fail("implementer-failed-next-attempt", 42)
	if got := len(noticesOfKind(t, pool, "LEGION-208", "worker-died")); got != 2 {
		t.Fatalf("the next attempt's failure left %d worker-died notices, want two", got)
	}
	var at phase.Phase
	if err := pool.QueryRow(context.Background(), "select phase from issues where key = 'LEGION-208'").Scan(&at); err != nil || at != phase.Implementing {
		t.Fatalf("the issue stands at %q (%v), want implementing: no failure holds it", at, err)
	}
}
