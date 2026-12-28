package workflow

import (
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestTheSettledSummaryLeavesOutAFailureTheReloadAlreadyToldItsRecipientAndKeepsItForAnother(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	pool := migratedPool(t)
	seedAt(t, pool, record.Issue{Key: key, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: key, Project: "LEGION",
		Title: "root", Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "U"}, phase.Testing)
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: key, Repo: "sjawhar/legion",
		Number: 42, Branch: "legion/" + key, HeadSHA: "head"})
	seedPhase(t, pool, record.PhaseRow{Issue: key, Role: claim.RoleImplementer, Claim: "implement-claim"})
	seedPhase(t, pool, record.PhaseRow{Issue: key, Role: claim.RoleTester, Claim: "tester-claim"})
	implementer, tester := roleToken(t, claim.RoleImplementer), roleToken(t, claim.RoleTester)
	seedRecord(t, pool, func(tx pgx.Tx) error {
		_, err := record.NewStore().MarkProcessed(t.Context(), tx, TaskCheckFailureSource,
			TaskCheckFailureKey(key, "sjawhar/legion", "head", "unit", claim.Token(implementer)))
		return err
	})
	applyRefusingNothing(t, pool, mergingEngine(), settledRunsAt("head", 1, []record.AttemptRun{{Name: "build", ID: 7}, {Name: "unit", ID: 8}}, "unit"))

	bodies := map[string]string{}
	for _, message := range roleMessagesOf(t, pool, key) {
		bodies[message.Role] = message.Body
	}
	if body := bodies[implementer]; !strings.Contains(body, "CI settled at head") || strings.Contains(body, `"unit" failed`) ||
		!strings.Contains(body, "Failures already reported are omitted from this summary.") {
		t.Fatalf("the implementer, told by the reload that unit failed at head, got the summary %q, want it without unit", body)
	}
	if body := bodies[tester]; !strings.Contains(body, `"unit" failed`) || strings.Contains(body, "already reported") {
		t.Fatalf("the tester, told nothing by the reload, got the summary %q, want it with unit failed", body)
	}
}
