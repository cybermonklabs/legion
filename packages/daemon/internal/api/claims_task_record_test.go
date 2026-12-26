package api

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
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
	const issue = "LEGION-208"
	h, _, _ := newEntryHarness(t)
	seedOwnersLine(t, h, issue)
	seedIssueAt(t, h, issue, phase.Accepting)
	reportedStep(t, h, issue, claim.RoleTester, 2, testedHead)
	architect := newLiveClaim(t, h, issue, claim.RoleArchitect)
	architect.betweenTurns(t)

	var open []record.Run
	if err := store.TransactWith(t.Context(), h.store.Pool(), pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) (err error) {
		open, err = record.NewStore().OpenRuns(ctx, tx, []string{issue})
		return err
	}); err != nil || len(open) != 1 {
		t.Fatalf("read the one seeded open acceptance run: got %+v, error %v", open, err)
	}
	acceptance := open[0]
	if at, ok := acceptance.Phase(); !ok || at != phase.Accepting || acceptance.Claim != architect.token || acceptance.Wait != nil {
		t.Fatalf("seeded run = %+v, want the architect's open acceptance with no wait", acceptance)
	}
	if generation := architect.claimNow(t).ServingRun(); generation != acceptance.Ref.Generation() {
		t.Fatalf("the architect serves generation %d, want the acceptance's %d", generation, acceptance.Ref.Generation())
	}

	initial := architect.task(t)
	if !strings.Contains(initial.Task, testedHead) || initial.DeliveryID != "" {
		t.Fatalf("the owner was answered %+v, want the acceptance task naming the tester's commit %s and no delivery id", initial, testedHead)
	}
	if told := ownerStepReasons(t, h); len(told) != 0 {
		t.Fatalf("the answer queued the owner-steps %q, want none", told)
	}

	if err := machineOf(t, architect).Handle(t.Context(), supervise.StreamTurnStart{Claim: architect.token}); err != nil {
		t.Fatalf("start the owner's acceptance turn: %v", err)
	}
	const waitingOn = "the remote check result"
	wakeAt := time.Now().UTC().Truncate(time.Second).Add(time.Hour)
	response := h.request(http.MethodPost, "/legion/v1/claims/wait", WaitRequest{
		ClaimToken: architect.token, SessionID: architect.session, Secret: architect.secret,
		WaitingOn: waitingOn, WakeAt: wakeAt.Format(time.RFC3339),
	}, nil)
	if response.Code != http.StatusOK {
		t.Errorf("declare acceptance wait = %d: %s", response.Code, response.Body)
	}
	architect.betweenTurns(t)
	for ask := 1; ask <= 2; ask++ {
		if got := architect.task(t); got != (taskAnswer{}) {
			t.Errorf("task ask %d without news returned %+v, want no task", ask, got)
		}
	}
	if response.Code != http.StatusOK {
		return
	}

	var declared WaitResponse
	decodeInto(t, response, &declared)
	if declared.Wait == nil || declared.Wait.ID == "" {
		t.Fatal("the accepted declaration returned no wait id")
	}
	id := declared.Wait.ID
	stored := storedWorkerRun(t, architect)
	if wait := stored.Wait; stored.Ref != acceptance.Ref || stored.Claim != architect.token || stored.Mark != record.RunOpen ||
		wait == nil || wait.ID != id || wait.Session != architect.session || wait.WaitingOn != waitingOn ||
		!wait.WakeAt.Equal(wakeAt) || wait.EndedAt != nil {
		t.Fatalf("run %v holds wait %+v, want %s standing on the owner's acceptance %v", stored.Ref, wait, id, acceptance.Ref)
	}

	response = h.request(http.MethodPost, "/legion/v1/claims/wait-news", WaitNewsRequest{
		ClaimToken: architect.token, SessionID: architect.session, Secret: architect.secret, WaitID: id,
		DeliveryKey: "remote-check-finished",
	}, nil)
	if response.Code != http.StatusOK {
		t.Fatalf("report acceptance wait news = %d: %s", response.Code, response.Body)
	}
	var news WaitNewsResponse
	decodeInto(t, response, &news)
	if !news.Ended {
		t.Fatalf("news of wait %s returned %+v, want the wait ended", id, news)
	}
	if got := architect.task(t); got != initial {
		t.Fatalf("the first task ask after news returned %+v, want the original acceptance task %+v", got, initial)
	}
	ended := storedWorkerRun(t, architect)
	if ended.Ref != acceptance.Ref || ended.Wait == nil || ended.Wait.ID != id || ended.Wait.EndedAt == nil {
		t.Fatalf("run %v holds wait %+v after news, want %s ended on acceptance %v", ended.Ref, ended.Wait, id, acceptance.Ref)
	}
}
