package api

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func (c liveClaim) betweenTurns(t *testing.T) {
	t.Helper()
	if err := machineOf(t, c).Handle(context.Background(), supervise.StreamTurnEnd{Claim: c.token}); err != nil {
		t.Fatalf("end the turn of %s: %v", c.token, err)
	}
	if held := c.claimNow(t); held.Pending != nil || held.State != supervise.StateIdle {
		t.Fatalf("%s once its turn ended holds %+v in %s, want nothing, idle", c.token, held.Pending, held.State)
	}
}

func resumeTaskOf(t *testing.T, h *harness, engine *workflow.Engine, key string) string {
	t.Helper()
	ctx := context.Background()
	tx, err := h.store.Pool().BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatalf("begin the read of the resume task of %s: %v", key, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	issue, err := record.NewStore().Issue(ctx, tx, key)
	if err != nil || issue == nil {
		t.Fatalf("read the record of %s: %+v, %v", key, issue, err)
	}
	s, err := engine.PromotedScope(ctx, tx, *issue, issue.RunWorkerAt(nil, "", issue.Phase))
	if err != nil {
		t.Fatalf("read the scope of %s for its resume task: %v", key, err)
	}
	task, err := engine.ResumeTask(ctx, tx, s)
	if err != nil {
		t.Fatalf("compose the resume task of %s: %v", key, err)
	}
	return task
}

// A phase worker level with its entry, owing its phase and up between turns with no task, is
// answered its phase's resume task
// (workflow.Engine.PhaseWorkerTask), with no delivery id: no start row, no delivery and no run
// is made for it. The owed route says it owes that phase, so the answer is one the completion
// route takes. A worker whose phase the issue has left is answered nothing.
//
// Its control (red-run.sh): the route's call of PhaseWorkerTask taken out, under which the worker
// is answered nothing.
func TestClaimTaskIsTheResumeTaskOfALevelPhaseWorkerWithNoTask(t *testing.T) {
	t.Parallel()
	h, engine, _ := newEntryHarness(t)
	seedIssueAt(t, h, "LEGION-208", phase.Testing)
	seedEntry(t, h, "LEGION-208", claim.RoleTester, 1)
	tester := newLiveClaim(t, h, "LEGION-208", claim.RoleTester)
	importBinds(t, h, "LEGION-208", tester)
	takeTask(t, h, tester.token, "outbox:entry-1", "test LEGION-208", 1, 1)
	tester.betweenTurns(t)
	tester.owes(t, "the testing phase of LEGION-208")

	got := tester.task(t)
	if want := resumeTaskOf(t, h, engine, "LEGION-208"); got.Task == "" || got.Task != want || got.DeliveryID != "" {
		t.Fatalf("the level tester was answered %+v, want the phase's resume task %q and no delivery id", got, want)
	}
	var starts int
	if err := h.store.Pool().QueryRow(context.Background(), `select count(*) from outbox where kind = 'supervise' and issue = 'LEGION-208'`).Scan(&starts); err != nil || starts != 0 {
		t.Fatalf("the answer left %d supervise rows (%v), want none", starts, err)
	}

	setIssue(t, h, "LEGION-208", func(issue *record.Issue) { issue.Phase = phase.Reviewing })
	if got := tester.task(t); got != (taskAnswer{}) {
		t.Fatalf("the tester of an issue in reviewing was answered %+v, want no task", got)
	}
}

// The same level tester with no import or task launch binding it is answered no resume task: the
// completion route refuses its completion HANDOFF_NO_RUN and the owed route says it owes nothing,
// so a resume task would ask for work no route takes (R34, spec.md:277). Its control is the test
// above, whose tester the import binds. Its fault: claim_task.go's binding check taken out, under
// which this tester is answered its phase's resume task.
func TestClaimTaskIsNoResumeTaskForALevelPhaseWorkerNothingBinds(t *testing.T) {
	t.Parallel()
	h, _, _ := newEntryHarness(t)
	seedIssueAt(t, h, "LEGION-208", phase.Testing)
	seedEntry(t, h, "LEGION-208", claim.RoleTester, 1)
	tester := newLiveClaim(t, h, "LEGION-208", claim.RoleTester)
	takeTask(t, h, tester.token, "outbox:entry-1", "test LEGION-208", 1, 1)
	tester.betweenTurns(t)
	tester.owesNothing(t)

	if got := tester.task(t); got != (taskAnswer{}) {
		t.Fatalf("the level tester nothing binds was answered %+v, want no task", got)
	}
	refused(t, h.complete(completionOf(t, tester, "test", headSHA, 1)), http.StatusConflict, "HANDOFF_NO_RUN")
}

func ownerStepReasons(t *testing.T, h *harness) []string {
	t.Helper()
	rows, err := h.store.Pool().Query(context.Background(), `select payload->>'reason' from outbox
		where kind = $1 and issue = 'LEGION-208' and payload->>'kind' = $2 order by id`, string(record.OutboxKindNotice), string(record.OwnerStepNotice))
	if err != nil {
		t.Fatalf("read the owner-steps: %v", err)
	}
	reasons, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the owner-steps: %v", err)
	}
	return reasons
}

// The issue's own architect, up between turns and owing the owner step of the acceptance the
// issue stands in, is answered that step's text (workflow.Engine.OwnersStepTask), the
// acceptance's resume task, with no delivery id, and the answer queues nothing.
//
// Its control (red-run.sh): the route's call of OwnersStepTask taken out, under which the owner
// is answered nothing. That an owner-step on its way leaves the owner answered nothing is the
// workflow's own test of OwnersStepTask (TestAnOwnerOwingItsAcceptanceIsAnsweredItsOwnerStep).
func TestClaimTaskIsTheOwnerStepOfAnOwnerOwingItsAcceptance(t *testing.T) {
	t.Parallel()
	h, _, _ := newEntryHarness(t)
	seedIssueAt(t, h, "LEGION-208", phase.Accepting)
	architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
	architect.betweenTurns(t)

	got := architect.task(t)
	if !strings.Contains(got.Task, "Resume the existing phase work.") || got.DeliveryID != "" {
		t.Fatalf("the owner was answered %+v, want the resume task of its acceptance and no delivery id", got)
	}
	if told := ownerStepReasons(t, h); len(told) != 0 {
		t.Fatalf("the answer queued the owner-steps %q, want none", told)
	}
}
