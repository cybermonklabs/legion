package api

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func newWaitWorker(t *testing.T) (*harness, *workflow.Engine, liveClaim) {
	t.Helper()
	h, engine, _ := newEntryHarness(t)
	seedIssueAt(t, h, "LEGION-208", phase.Implementing)
	return h, engine, newLiveClaim(t, h, "LEGION-208", claim.RoleImplementer)
}

func declareWorkerWait(t *testing.T, c liveClaim, text string) *WaitView {
	t.Helper()
	response := c.h.request(http.MethodPost, "/legion/v1/claims/wait", WaitRequest{
		ClaimToken: c.token, SessionID: c.session, Secret: c.secret, WaitingOn: text,
		WakeAt: time.Now().UTC().Add(time.Hour).Format(time.RFC3339),
	}, nil)
	if response.Code != http.StatusOK {
		t.Fatalf("declare wait = %d: %s", response.Code, response.Body)
	}
	var answer WaitResponse
	decodeInto(t, response, &answer)
	if answer.Wait == nil || answer.Wait.ID == "" {
		t.Fatalf("declaration returned no wait: %+v", answer)
	}
	return answer.Wait
}

func storedWorkerRun(t *testing.T, c liveClaim) record.Run {
	t.Helper()
	var run record.Run
	var found bool
	if err := store.TransactWith(t.Context(), c.h.store.Pool(), pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		run, found, err = record.NewStore().RunOfClaim(ctx, tx, c.issue, 1, c.token)
		return err
	}); err != nil || !found {
		t.Fatalf("read worker run: found %t, error %v", found, err)
	}
	return run
}

func TestADeclaredWaitBelongsToItsStoredRunAndSurvivesASameSessionRestart(t *testing.T) {
	h, _, worker := newWaitWorker(t)
	before := storedWorkerRun(t, worker)
	wait := declareWorkerWait(t, worker, "  the check result  ")
	after := storedWorkerRun(t, worker)
	if after.Ref != before.Ref || after.Wait == nil || after.Wait.ID != wait.ID || after.Claim != worker.token {
		t.Fatalf("wait changed its run: before %+v, after %+v, answer %+v", before, after, wait)
	}
	if wait.WaitingOn != "the check result" || wait.Task != before.Ref.Task().String() || wait.Attempt != before.Ref.Starts() || wait.DeclaredAt.IsZero() {
		t.Fatalf("wait lost its declaration or run stamps: %+v", wait)
	}
	if wait.TakenDelivery == "" || wait.TakenDelivery != worker.claimNow(t).Pending.ID {
		t.Fatalf("wait names no confirmed work delivery: %+v", wait)
	}
	h.supervisor.restart(t, worker.token)
	if got := worker.owed(t).Wait; got == nil || got.ID != wait.ID {
		t.Fatalf("same-session restart lost wait: %+v", got)
	}
}

func TestWaitValidationAndForeignSessionsLeaveNoDeclarationOrTimer(t *testing.T) {
	for _, tc := range []struct {
		name, text, wake, session, code, message string
		status                                   int
	}{
		{name: "empty text", text: "  ", code: "WAIT_TEXT_REQUIRED", status: http.StatusBadRequest},
		{name: "invalid time", text: "the check", wake: "tomorrow", code: "WAIT_TIME_INVALID", status: http.StatusBadRequest},
		{name: "too soon", text: "the check", wake: time.Now().UTC().Add(30 * time.Second).Format(time.RFC3339), code: "WAIT_TOO_SOON", status: http.StatusBadRequest},
		{name: "too far", text: "the check", wake: time.Now().UTC().Add(24*time.Hour + time.Minute).Format(time.RFC3339), code: "WAIT_TOO_FAR", status: http.StatusBadRequest},
		{name: "another session", text: "the check", session: "another-session", message: claim.SameAgentRefusal.Message, status: claim.SameAgentRefusal.Status},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, _, worker := newWaitWorker(t)
			wake, session := tc.wake, tc.session
			if wake == "" {
				wake = time.Now().UTC().Add(time.Hour).Format(time.RFC3339)
			}
			if session == "" {
				session = worker.session
			}
			response := h.request(http.MethodPost, "/legion/v1/claims/wait", WaitRequest{
				ClaimToken: worker.token, SessionID: session, Secret: worker.secret, WaitingOn: tc.text, WakeAt: wake,
			}, nil)
			if tc.message != "" {
				wantRefusal(t, response, tc.status, tc.message)
			} else {
				refused(t, response, tc.status, tc.code)
			}
			if run := storedWorkerRun(t, worker); run.Wait != nil {
				t.Fatalf("refused declaration wrote a wait: %+v", run.Wait)
			}
			var timers int
			if err := h.store.Pool().QueryRow(t.Context(), "select count(*) from outbox where kind = 'wait_due'").Scan(&timers); err != nil || timers != 0 {
				t.Fatalf("refused declaration queued %d timers, error %v", timers, err)
			}
		})
	}
}

func TestOldWaitNewsAndTimeCannotCancelAReplacement(t *testing.T) {
	h, engine, worker := newWaitWorker(t)
	first := declareWorkerWait(t, worker, "the first result")
	second := declareWorkerWait(t, worker, "the second result")
	if first.ID == second.ID {
		t.Fatal("replacement reused the declaration id")
	}
	response := h.request(http.MethodPost, "/legion/v1/claims/wait-news", WaitNewsRequest{
		ClaimToken: worker.token, SessionID: worker.session, Secret: worker.secret, WaitID: first.ID, DeliveryKey: "old-news",
	}, nil)
	var answer WaitNewsResponse
	decodeInto(t, response, &answer)
	if response.Code != http.StatusOK || answer.Ended {
		t.Fatalf("old news ended replacement: %d, %+v", response.Code, answer)
	}
	if _, err := intake.ApplyFact(t.Context(), h.store.Pool(), "test", "old-wait-time", intake.WaitDue{Issue: worker.issue, ID: first.ID}, engine); err != nil {
		t.Fatal(err)
	}
	if got := worker.owed(t).Wait; got == nil || got.ID != second.ID {
		t.Fatalf("old event cancelled replacement: %+v", got)
	}
	response = h.request(http.MethodPost, "/legion/v1/claims/wait-news", WaitNewsRequest{
		ClaimToken: worker.token, SessionID: worker.session, Secret: worker.secret, WaitID: second.ID, DeliveryKey: "new-news",
	}, nil)
	decodeInto(t, response, &answer)
	if response.Code != http.StatusOK || !answer.Ended || worker.owed(t).Wait != nil {
		t.Fatalf("current news failed to end its wait: %d, %+v", response.Code, answer)
	}
}

func TestRunEndCancelsItsWaitWithoutChangingTheOriginalRunReference(t *testing.T) {
	h, engine, worker := newWaitWorker(t)
	wait := declareWorkerWait(t, worker, "the result")
	run := storedWorkerRun(t, worker)
	if err := store.Transact(t.Context(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if _, _, err := record.NewStore().EndRun(ctx, tx, run.Ref); err != nil {
			return err
		}
		return (workflow.WaitReconciler{Engine: engine}).SettleFact(ctx, tx)
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.TransactWith(t.Context(), h.store.Pool(), pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		kept, found, err := record.NewStore().Run(ctx, tx, run.Ref)
		if err == nil && (!found || kept.Ref != run.Ref || kept.Wait == nil || kept.Wait.ID != wait.ID || kept.Wait.EndCause != "run ended" || kept.Wait.EndedAt == nil) {
			t.Fatalf("ended run lost its original wait record: %+v, found %t", kept, found)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestAWaitOneMinuteInsideTheMaximumIsRecorded(t *testing.T) {
	h, _, worker := newWaitWorker(t)
	response := h.request(http.MethodPost, "/legion/v1/claims/wait", WaitRequest{
		ClaimToken: worker.token, SessionID: worker.session, Secret: worker.secret, WaitingOn: "the check",
		WakeAt: time.Now().UTC().Add(24*time.Hour - time.Minute).Format(time.RFC3339),
	}, nil)
	if response.Code != http.StatusOK {
		t.Fatalf("wait inside the maximum = %d: %s", response.Code, response.Body)
	}
	if run := storedWorkerRun(t, worker); run.Wait == nil || run.Wait.EndedAt != nil {
		t.Fatalf("wait inside the maximum was not recorded: %+v", run)
	}
}

func TestAWaitTimeWithoutIdleReleaseQueuesTheWorkersOriginalBranchAndText(t *testing.T) {
	now := time.Now().UTC()
	h, engine, _ := newWorkflowHarness(t, workflow.Config{
		Project: testProject, Repositories: testRepositories, ReviewRoundCap: 3,
		Steps: config.DesignGateRootIssues.Steps(),
		Clock: func() time.Time { return now },
	})
	seedIssueAt(t, h, "LEGION-208", phase.Implementing)
	worker := newLiveClaim(t, h, "LEGION-208", claim.RoleImplementer)
	wait := declareWorkerWait(t, worker, "the remote check")
	run := storedWorkerRun(t, worker)
	now = wait.WakeAt
	if _, err := intake.ApplyFact(t.Context(), h.store.Pool(), "test", "current-wait-time", intake.WaitDue{Issue: worker.issue, ID: wait.ID}, engine); err != nil {
		t.Fatal(err)
	}
	ended := storedWorkerRun(t, worker)
	if ended.Ref != run.Ref || ended.Wait == nil || ended.Wait.EndCause != "its time came" || ended.Wait.EndedAt == nil {
		t.Fatalf("time wake changed the run or left the wait standing: %+v", ended)
	}
	var branch, text string
	if err := h.store.Pool().QueryRow(t.Context(), `select coalesce(payload->>'branch', ''), payload->>'task'
		from outbox where kind = 'supervise' and payload->>'waitId' = $1`, wait.ID).Scan(&branch, &text); err != nil {
		t.Fatal(err)
	}
	// A start names a branch only where it is a task's own (record.SuperviseRequest.Branch, which
	// validateOutboxPayload refuses for the issue's own branch): a start that names none works on
	// the issue's own branch, so that is the branch it queues.
	if branch == "" {
		branch = claim.IssueBranch(worker.issue)
	}
	if branch != run.Branch || text == "" || !strings.Contains(text, wait.WaitingOn) {
		t.Fatalf("time wake lost its branch or wait text: branch %q, task %q, run %+v", branch, text, run)
	}
}
