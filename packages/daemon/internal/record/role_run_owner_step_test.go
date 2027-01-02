package record

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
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
	run := supervise.OwnerStepRun{Task: "default", Kind: "step", Place: 5, Starts: 1}
	must(t, st.PutDelivery(ctx, token, supervise.Delivery{ID: "outbox:7", Task: "Accept " + issue.Key + ".", Phase: phase.Accepting,
		Generation: issue.Generation, QueuedAt: time.Now().UTC(), MinPluginContract: 1, OwnerStep: &run}))

	read := func() *supervise.Delivery {
		t.Helper()
		var held *supervise.Delivery
		inTx(t, st, func(tx pgx.Tx) {
			got, err := records.RoleRun(ctx, tx, token, issue, claim.RoleArchitect)
			must(t, err)
			if got.Claim == nil {
				t.Fatalf("the role run of %s read no claim", token)
			}
			held = got.Claim.Pending
		})
		return held
	}
	if held := read(); held == nil || held.ID != "outbox:7" || held.OwnerStep == nil || *held.OwnerStep != run {
		t.Fatalf("the role run's claim holds %+v, want outbox:7 carrying the owner step of run %+v", held, run)
	}

	inTx(t, st, func(tx pgx.Tx) {
		if _, err := tx.Exec(ctx, `update pending_task_deliveries set delivery_id = 'outbox:8' where claim_token = $1`, string(token)); err != nil {
			t.Fatalf("write a later task over the delivery: %v", err)
		}
	})
	if held := read(); held == nil || held.ID != "outbox:8" || held.OwnerStep != nil {
		t.Fatalf("the role run's claim holds %+v, want outbox:8 carrying no owner step", held)
	}
}
