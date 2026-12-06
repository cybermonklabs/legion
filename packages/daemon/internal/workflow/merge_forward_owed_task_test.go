package workflow

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The take of the task of b's tester reads the merge of b's head as owed to the implementer, on b's
// own pull request (MergeForwardOwed). Task a, which merges, has the reviewer's step, and b, which
// does not, stands at its tester's step, with the implementer's ask made in testing on b's #45
// (otherRoleIssue). a's #42 is seeded again asking nothing, so only b's #45 owes the merge.
//
// The fault it catches is a take that reads the issue's pull request, which is the pull request of
// the task that merges (its control: MergeForwardOwed reading the issue's own pull request,
// record.Store.PullRequestRow, under which the take reads a's #42 and finds no merge owed).
func TestTheTakeOfATaskOfAnotherRoleReadsTheMergeOwedOnItsOwnPullRequest(t *testing.T) {
	t.Parallel()
	askedInTesting := ownTaskAsk(phase.Testing)
	pool := migratedPool(t)
	engine := otherRoleIssue(t, pool, phase.Testing, &askedInTesting)
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion", Number: 42,
		Branch: claim.IssueBranch("LEGION-208"), Base: "main", HeadSHA: ownTaskHeadA, ConflictingHead: ownTaskHeadA, Failing: []string{}})
	if mf := ownTaskPullRequest(t, pool, "a").MergeForward; mf != nil {
		t.Fatalf("a's #42 seeded again holds the ask %+v, want none", mf)
	}

	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		asked, owed, err := MergeForwardOwed(ctx, engine.store, tx, "LEGION-208", claim.RoleTester, agentClaim(t, "LEGION-208", "tester"))
		if err == nil && (!owed || asked != claim.RoleImplementer) {
			t.Errorf("the take of b's tester reads the merge owed to %q (owed %t), want b's #45's ask of the implementer", asked, owed)
		}
		return err
	})
}
