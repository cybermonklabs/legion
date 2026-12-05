package record

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// A claim read for two roles in one RoleRuns call, the claim of an agent whose key names a tester's
// step and a reviewer's step running at one time, holds the queued rows of both roles, and its
// claim reads its own role and the entries it records of the other.
func TestRoleRunsReadsEveryRoleATokenIsReadFor(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	issue := issueFixture("LEGION-289")
	project, err := claim.ProjectToken("LEGION")
	must(t, err)
	token, err := claim.NewToken(project, issue.Key, claim.RoleTester)
	must(t, err)
	inTx(t, st, func(tx pgx.Tx) {
		must(t, records.PutIssue(ctx, tx, issue))
		for _, request := range []SuperviseRequest{
			{Op: "start", Tree: issue.Tree, Role: claim.RoleTester, Generation: issue.Generation, Phase: phase.Testing, Entry: 4, Task: "Test task a."},
			{Op: "start", Tree: issue.Tree, Role: claim.RoleReviewer, Claim: token, Generation: issue.Generation, Phase: phase.Reviewing, Entry: 1,
				Task: "Review task b."},
		} {
			row, err := NewOutboxRow(issue.Key, request, time.Now().UTC())
			must(t, err)
			must(t, records.Enqueue(ctx, tx, row))
		}
	})
	must(t, st.PutClaim(ctx, supervise.Claim{Token: token, Project: issue.Project, Tree: issue.Tree, Issue: issue.Key,
		Role: claim.RoleTester, Generation: issue.Generation, State: supervise.StateIdle, GivenEntry: 4}))

	inTx(t, st, func(tx pgx.Tx) {
		runs, err := records.RoleRuns(ctx, tx, []RoleRunKey{
			{Token: token, Issue: issue.Key, Role: claim.RoleTester, Generation: issue.Generation},
			{Token: token, Issue: issue.Key, Role: claim.RoleReviewer, Generation: issue.Generation},
		})
		must(t, err)
		run := runs[token]
		roles := map[claim.Role]int64{}
		for _, queued := range run.Queued {
			roles[queued.Request.Role] = queued.Request.Entry
		}
		if len(run.Queued) != 2 || roles[claim.RoleTester] != 4 || roles[claim.RoleReviewer] != 1 {
			t.Fatalf("the run of %s read for the tester and the reviewer holds %+v, want the tester's start of entry 4 and the reviewer's of entry 1",
				token, run.Queued)
		}
		if run.Claim == nil || run.Claim.Role != claim.RoleTester || run.Claim.GivenEntryOf(claim.RoleTester) != 4 {
			t.Fatalf("the run's claim = %+v, want the tester's own, given the tester's entry 4", run.Claim)
		}
	})
}
