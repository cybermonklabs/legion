package record

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestARoleRunReadsTheOwnerStepItsHeldTaskCarries(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	issue := issueFixture("LEGION-290")
	project, err := claim.ProjectToken("LEGION")
	must(t, err)
	token, err := claim.NewToken(project, issue.Key, claim.RoleArchitect)
	must(t, err)
	inTx(t, st, func(tx pgx.Tx) {
		must(t, writeIssue(ctx, tx, records, issue))
	})
	must(t, claimWritten(st.PutClaim(ctx, supervise.Claim{Token: token, Project: issue.Project, Tree: issue.Tree, Issue: issue.Key,
		Role: claim.RoleArchitect, Generation: issue.Generation, State: supervise.StateIdle})))

	inTx(t, st, func(tx pgx.Tx) {
		if _, err := tx.Exec(ctx, `update pending_task_deliveries set delivery_id = 'outbox:8' where claim_token = $1`, string(token)); err != nil {
			t.Fatalf("write a later task over the delivery: %v", err)
		}
	})
}
