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

// A role run's claim holds its task with the run of the owner step that task carries
// (supervise.Delivery.OwnerStep), the boot's start of an owner step for an architect on an older
// plugin: the owner-step rule reads it there to pass over an owner holding that task
// (workflow's ownerHoldsAcceptanceTask). The column is read under the task's own delivery id, so
// a run left by a task this delivery replaced names nothing.
//
// Its red: the read before this test, which named no owner step on any held task, so the
// catch-up at the relaunch's ready told the step a second time (the told-once test's no-split
// case, prs2-green-r7-992b9d96).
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
	must(t, st.PutClaim(ctx, supervise.Claim{Token: token, Project: issue.Project, Tree: issue.Tree, Issue: issue.Key,
		Role: claim.RoleArchitect, Generation: issue.Generation, State: supervise.StateIdle}))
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

	// A later task written by a daemon that names no owner step leaves the column as it was, under
	// the earlier delivery's id; the read names no owner step on the later task.
	inTx(t, st, func(tx pgx.Tx) {
		if _, err := tx.Exec(ctx, `update pending_task_deliveries set delivery_id = 'outbox:8' where claim_token = $1`, string(token)); err != nil {
			t.Fatalf("write a later task over the delivery: %v", err)
		}
	})
	if held := read(); held == nil || held.ID != "outbox:8" || held.OwnerStep != nil {
		t.Fatalf("the role run's claim holds %+v, want outbox:8 carrying no owner step", held)
	}
}
