package daemon

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestARefusedReassertKeepsTheDaemonsStatusAndTellsTheArchitect(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-46"
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	// A session parked the issue in Dispatch, but its record kept the daemon's status.
	seedRecord(t, pool, keptSeed(issue, "in_progress", "backlog"))
	engine := keptEngine(records)
	write := record.ReassertStatusWrite("in_progress", "backlog", 10)
	row := queueStatusRow(t, pool, issue, write, []intake.Handler{engine}, refusedForGood)
	row.client.issue.Status, row.client.issue.LastSeq = "backlog", write.ObservedSeq
	// Use the plain Dispatch fake so the read is at the very sequence being reasserted.
	row.runner.dispatch = &row.client.outboxDispatch
	row.run()

	if got := row.client.statuses; !slices.Equal(got, []string{"in_progress"}) || row.queued() {
		t.Fatalf("status attempts = %v, row still queued = %t; want one refused set-back and the row finished", got, row.queued())
	}
	if got := recordOf(t, pool, records, issue); got.Status != "in_progress" || !record.InLegionsWork(got) {
		t.Errorf("record after the refused re-assertion = %s in %s; want in_progress, still in work", got.Status, got.Phase)
	}
	told := noticesOfKind(t, pool, issue, "message-refused")
	if len(told) != 1 || told[0].Role != claim.RoleArchitect || !strings.Contains(told[0].Reason, "the two disagree") {
		t.Errorf("refusal notices = %+v; want one telling the architect that the record and Dispatch disagree", told)
	}
}

func TestAStatusRowDroppedByAStopDoesNotTellOfItsRefusal(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-46"
	ctx := t.Context()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	seedRecord(t, pool, keptSeed(issue, "testing", "in_progress"))
	engine := keptEngine(records)
	write := record.OrdinaryStatusWrite("testing", "in_progress", "")
	write.Generation, write.Entry = 1, 1
	row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, issue, write, time.Now()))
	client := &outboxDispatch{issue: dispatch.Issue{Key: issue, Status: "in_progress", LastSeq: 10}, statusErr: refusedForGood.err}
	runner := &outbox{pool: pool, records: records, dispatch: client, now: time.Now, log: quietLogger(), handlers: []intake.Handler{engine}}

	cause := runner.runPayload(ctx, row, write, new(bool))
	if !errors.Is(cause, refusedForGood.err) || !slices.Equal(client.statuses, []string{"testing"}) {
		t.Fatalf("status attempts = %v, run ended with %v; want Dispatch's permanent refusal of testing", client.statuses, cause)
	}
	// Apply the stop before the refusal settles: it drops the row but leaves its fence current.
	keptPersonsMove(t, pool, engine, 101, "backlog")
	if rows := statusRowsOf(t, pool, issue); rows != 0 {
		t.Fatalf("stop left %d status rows; want none", rows)
	}
	if late, err := runner.outlived(ctx, row, write); err != nil || late {
		t.Fatalf("dropped status row is late = %t, error = %v; want its fence unchanged", late, err)
	}
	if err := runner.settleMoved(ctx, row, write, cause); err != cause {
		t.Fatalf("settling the refusal returned %v, want the original refusal %v", err, cause)
	}
	if told := noticesOfKind(t, pool, issue, "message-refused"); len(told) != 0 {
		t.Errorf("settle queued a refusal notice for the dropped row: %+v", told)
	}
}
