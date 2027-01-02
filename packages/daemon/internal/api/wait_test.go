package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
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
	t.Parallel()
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
	t.Parallel()
	for _, tc := range []struct {
		name, text, wake, session, code, message string
		ahead                                    time.Duration
		status                                   int
	}{
		{name: "empty text", text: "  ", code: "WAIT_TEXT_REQUIRED", status: http.StatusBadRequest},
		{name: "invalid time", text: "the check", wake: "tomorrow", code: "WAIT_TIME_INVALID", status: http.StatusBadRequest},
		{name: "too far", text: "the check", ahead: 24*time.Hour + time.Minute, code: "WAIT_TOO_FAR", status: http.StatusBadRequest},
		{name: "another session", text: "the check", session: "another-session", message: claim.SameAgentRefusal.Message, status: claim.SameAgentRefusal.Status},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, _, worker := newWaitWorker(t)
			wake, session := tc.wake, tc.session
			if wake == "" {
				wake = time.Now().UTC().Add(time.Hour).Format(time.RFC3339)
			}
			if tc.ahead != 0 {
				wake = time.Now().UTC().Add(tc.ahead).Format(time.RFC3339)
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

func TestAWaitUnderAMinuteAheadOrAlreadyPastIsTaken(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		ahead         time.Duration
		dueAtDeclared bool
	}{
		{name: "thirty seconds ahead", ahead: 30 * time.Second},
		{name: "a minute past", ahead: -time.Minute, dueAtDeclared: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, _, worker := newWaitWorker(t)
			wakeAt := time.Now().UTC().Add(tc.ahead).Truncate(time.Second)
			response := h.request(http.MethodPost, "/legion/v1/claims/wait", WaitRequest{
				ClaimToken: worker.token, SessionID: worker.session, Secret: worker.secret, WaitingOn: "the check", WakeAt: wakeAt.Format(time.RFC3339),
			}, nil)
			if response.Code != http.StatusOK {
				t.Fatalf("a wait until %s = %d: %s, want it taken", wakeAt, response.Code, response.Body)
			}
			var answer WaitResponse
			decodeInto(t, response, &answer)
			if answer.Wait == nil || !answer.Wait.WakeAt.Equal(wakeAt) {
				t.Fatalf("the declaration answered %+v, want a wait until %s", answer.Wait, wakeAt)
			}
			if run := storedWorkerRun(t, worker); run.Wait == nil || run.Wait.ID != answer.Wait.ID || !run.Wait.WakeAt.Equal(wakeAt) || run.Wait.EndedAt != nil {
				t.Fatalf("the stored wait is %+v, want %s until %s standing", run.Wait, answer.Wait.ID, wakeAt)
			}
			due := wakeAt
			if tc.dueAtDeclared {
				due = answer.Wait.DeclaredAt
			}
			var timers int
			var at *time.Time
			if err := h.store.Pool().QueryRow(t.Context(), "select count(*), min(next_at) from outbox where kind = 'wait_due' and payload->>'id' = $1",
				answer.Wait.ID).Scan(&timers, &at); err != nil {
				t.Fatal(err)
			}
			if timers != 1 || at == nil || !at.Equal(due) {
				t.Fatalf("the wait %s has %d timers due at %v, want one due at %s", answer.Wait.ID, timers, at, due)
			}
		})
	}
}

func TestOldWaitNewsAndTimeCannotCancelAReplacement(t *testing.T) {
	t.Parallel()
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

func TestWaitNewsOfAWaitIDThatHoldsASlashEndsExactlyThatWait(t *testing.T) {
	t.Parallel()
	h, _, worker := newWaitWorker(t)
	run := storedWorkerRun(t, worker)
	const id = "news/for-the-check"
	at := time.Now().UTC().Truncate(time.Microsecond)
	if err := store.Transact(t.Context(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutRunWait(ctx, tx, run.Ref, worker.token, record.RunWait{ID: id, WaitingOn: "the check result",
			WakeAt: at.Add(time.Hour), DeclaredAt: at, Session: worker.session, TakenEntry: run.Entry.Entry})
	}); err != nil {
		t.Fatal(err)
	}
	news := func(waitID string) WaitNewsResponse {
		t.Helper()
		response := h.request(http.MethodPost, "/legion/v1/claims/wait-news", WaitNewsRequest{
			ClaimToken: worker.token, SessionID: worker.session, Secret: worker.secret, WaitID: waitID,
		}, nil)
		if response.Code != http.StatusOK {
			t.Fatalf("news of %q = %d: %s, want 200", waitID, response.Code, response.Body)
		}
		var answer WaitNewsResponse
		decodeInto(t, response, &answer)
		return answer
	}
	for _, other := range []string{"news", id + "/" + id} {
		if answer := news(other); answer.Ended {
			t.Fatalf("news of %q = %+v, want no wait ended: no wait's whole id is %q", other, answer, other)
		}
		if run := storedWorkerRun(t, worker); run.Wait == nil || run.Wait.ID != id || run.Wait.EndedAt != nil {
			t.Fatalf("news of %q changed the stored wait: %+v", other, run.Wait)
		}
	}
	if answer := news(id); !answer.Ended {
		t.Fatalf("news of %q = %+v, want its wait ended", id, answer)
	}
	if run := storedWorkerRun(t, worker); run.Wait == nil || run.Wait.ID != id || run.Wait.EndedAt == nil ||
		run.Wait.EndCause != "news reached the session" || run.Wait.EndedBy != "news:"+id {
		t.Fatalf("the stored wait after its news is %+v, want %q ended by that news", run.Wait, id)
	}
}

func TestOnlyTheClaimsOwnUpdateAskKeyLeavesItsDeclaredWaitStanding(t *testing.T) {
	t.Parallel()
	h, _, worker := newWaitWorker(t)
	wait := declareWorkerWait(t, worker, "the remote check")
	other, err := claim.AgentToken(testProject, worker.issue, "implementer-2")
	if err != nil {
		t.Fatal(err)
	}
	news := func(key string) WaitNewsResponse {
		t.Helper()
		response := h.request(http.MethodPost, "/legion/v1/claims/wait-news", WaitNewsRequest{
			ClaimToken: worker.token, SessionID: worker.session, Secret: worker.secret, WaitID: wait.ID, DeliveryKey: key,
		}, nil)
		if response.Code != http.StatusOK {
			t.Fatalf("news under %q = %d: %s", key, response.Code, response.Body)
		}
		var answer WaitNewsResponse
		decodeInto(t, response, &answer)
		return answer
	}

	own := "legion-update-ask:" + string(worker.token) + ":71:1797665400123456"
	before := "legion-update-ask:" + string(worker.token) + ":71"
	counted := own + ":r2"
	if kept, err := store.PublishedNoticeKeyKept(t.Context(), h.store.Pool(), counted); err != nil || kept {
		t.Fatalf("the non-Codex control key %q must be unissued, got kept %t, error %v", counted, kept, err)
	}
	for _, key := range []string{own, "envoy.role.forward." + own, before, "envoy.role.forward." + before,
		counted, "envoy.role.forward." + counted} {
		if answer := news(key); !answer.UpdateAsk || answer.Ended {
			t.Fatalf("the claim's own update ask under %q = %+v, want it answered as an update ask with the wait not ended", key, answer)
		}
		if run := storedWorkerRun(t, worker); run.Wait == nil || run.Wait.ID != wait.ID || run.Wait.EndedAt != nil || run.Wait.EndCause != "" {
			t.Fatalf("the claim's own update ask under %q ended its stored wait: %+v", key, run.Wait)
		}
		if got := worker.owed(t).Wait; got == nil || got.ID != wait.ID {
			t.Fatalf("the claim's own update ask under %q took the wait out of the owed answer: %+v", key, got)
		}
	}

	if answer := news("envoy.role.forward.legion-update-ask:" + string(other) + ":71:1797665400123456"); answer.UpdateAsk || !answer.Ended {
		t.Fatalf("another claim's update-ask key = %+v, want ordinary news that ends the wait", answer)
	}
	if run := storedWorkerRun(t, worker); run.Wait == nil || run.Wait.ID != wait.ID || run.Wait.EndedAt == nil ||
		run.Wait.EndCause != "news reached the session" {
		t.Fatalf("another claim's update-ask key left the stored wait %+v, want it ended by news", run.Wait)
	}
	if got := worker.owed(t).Wait; got != nil {
		t.Fatalf("the owed answer still names the wait %+v after ordinary news ended it", got)
	}
}

func TestCodexWaitNewsExemptsOnlyIssuedUpdateAskKeys(t *testing.T) {
	t.Parallel()
	h, _, _ := newEntryHarness(t)
	const issue, session = "LEGION-208", "ses_wait_codex"
	seedIssueAt(t, h, issue, phase.Implementing)
	token, boot := h.launchIn(issue, issue, claim.RoleImplementer)
	registered := h.registered(boot, session)
	if response := h.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{
		ClaimToken: token, SessionID: session, Secret: registered.Secret, Generation: h.stored(token).Generation,
	}, nil); response.Code != http.StatusNoContent {
		t.Fatalf("ready = %d: %s", response.Code, response.Body)
	}
	seedCompactionBackend(t, h, token, runtime.BackendCodex, h.stored(token).SessionFile)
	worker := liveClaim{h: h, token: token, session: session, secret: registered.Secret, issue: issue, tree: issue}
	if c := worker.claimNow(t); c.State != supervise.StateReady || c.RecordedSessionBackend() != runtime.BackendCodex {
		t.Fatalf("the authenticated claim is %s on %q, want ready on Codex", c.State, c.RecordedSessionBackend())
	}

	ctx, pool := t.Context(), h.store.Pool()
	at := time.Now().UTC().Truncate(time.Microsecond)
	issued := record.UpdateAskKey(token, 71, at)
	countedBase := record.UpdateAskKey(token, 73, at)
	countedIssued := countedBase + ":r2"
	other, err := claim.AgentToken(testProject, issue, "implementer-2")
	if err != nil {
		t.Fatal(err)
	}
	otherIssued := record.UpdateAskKey(other, 73, at) + ":r2"
	for _, key := range []string{issued, countedIssued, otherIssued} {
		if err := store.KeepPublishedNoticeKey(ctx, pool, key); err != nil {
			t.Fatal(err)
		}
	}
	unissued := record.UpdateAskKey(token, 72, at)
	unissuedCount := countedBase + ":r3"
	for _, key := range []string{unissued, countedBase, unissuedCount} {
		_, valid := record.CanonicalUpdateAskKey(token, key)
		if kept, err := store.PublishedNoticeKeyKept(ctx, pool, key); err != nil || kept || !valid {
			t.Fatalf("the control key %q must be valid and unissued, got valid %t, kept %t, error %v", key, valid, kept, err)
		}
	}
	news := func(t *testing.T, id, key string) WaitNewsResponse {
		t.Helper()
		response := h.request(http.MethodPost, "/legion/v1/claims/wait-news", WaitNewsRequest{
			ClaimToken: token, SessionID: session, Secret: registered.Secret, WaitID: id, DeliveryKey: key,
		}, nil)
		if response.Code != http.StatusOK {
			t.Fatalf("news under %q = %d: %s", key, response.Code, response.Body)
		}
		var answer WaitNewsResponse
		decodeInto(t, response, &answer)
		return answer
	}

	const forwarded = "envoy.role.forward."
	for i, tc := range []struct {
		name, key string
		updateAsk bool
	}{
		{name: "issued base", key: issued, updateAsk: true},
		{name: "issued forwarded base", key: forwarded + issued, updateAsk: true},
		{name: "issued counted attempt", key: countedIssued, updateAsk: true},
		{name: "issued forwarded counted attempt", key: forwarded + countedIssued, updateAsk: true},
		{name: "unissued forwarded base", key: forwarded + unissued},
		{name: "unissued count of issued logical key", key: unissuedCount},
		{name: "unissued forwarded count of issued logical key", key: forwarded + unissuedCount},
		{name: "issued other claim", key: otherIssued},
		{name: "issued forwarded other claim", key: forwarded + otherIssued},
		{name: "arbitrary wrapper", key: "arbitrary." + countedIssued},
		{name: "forwarded arbitrary wrapper", key: forwarded + "arbitrary." + countedIssued},
		{name: "repeated forward wrapper", key: forwarded + forwarded + countedIssued},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := fmt.Sprintf("the-check-%d", i)
			standingRunWait(t, h, worker, id, at.Add(time.Hour))
			if wait := storedWorkerRun(t, worker).Wait; wait == nil || wait.ID != id || wait.EndedAt != nil {
				t.Fatalf("the control wait is %+v, want %q standing before news", wait, id)
			}
			want := WaitNewsResponse{UpdateAsk: tc.updateAsk, Ended: !tc.updateAsk}
			if answer := news(t, id, tc.key); answer != want {
				t.Fatalf("news under %q = %+v, want %+v", tc.key, answer, want)
			}
			wait := storedWorkerRun(t, worker).Wait
			if wait == nil || wait.ID != id {
				t.Fatalf("news under %q left the stored wait %+v, want %q", tc.key, wait, id)
			}
			if tc.updateAsk {
				if wait.EndedAt != nil || wait.EndCause != "" || wait.EndedBy != "" {
					t.Fatalf("issued update ask %q ended its stored wait: %+v", tc.key, wait)
				}
			} else if wait.EndedAt == nil || wait.EndCause == "" || wait.EndedBy != "news:"+id {
				t.Fatalf("ordinary news under %q left the stored wait %+v, want %q ended by its own news", tc.key, wait, id)
			}
		})
	}
}

func TestRunEndCancelsItsWaitWithoutChangingTheOriginalRunReference(t *testing.T) {
	t.Parallel()
	h, engine, worker := newWaitWorker(t)
	wait := declareWorkerWait(t, worker, "the result")
	run := storedWorkerRun(t, worker)
	if err := store.Transact(t.Context(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if _, _, err := record.NewStore().EndRun(ctx, tx, run.Ref, ""); err != nil {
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
	t.Parallel()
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
	t.Parallel()
	now := time.Now().UTC()
	h, engine, _ := newWorkflowHarness(t, workflow.Config{
		Project: testProject, Repositories: testRepositories,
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
	if branch == "" {
		branch = claim.IssueBranch(worker.issue)
	}
	if branch != run.Branch || text == "" || !strings.Contains(text, wait.WaitingOn) {
		t.Fatalf("time wake lost its branch or wait text: branch %q, task %q, run %+v", branch, text, run)
	}
}

func TestAWaitDeclaredInATurnOfNoEntryKeepsTheEntryItsRoleServes(t *testing.T) {
	t.Parallel()
	h, engine, _ := newEntryHarness(t)
	seedIssueAt(t, h, "LEGION-208", phase.Implementing)
	seedEntry(t, h, "LEGION-208", claim.RoleImplementer, 2)
	worker := newLiveClaim(t, h, "LEGION-208", claim.RoleImplementer)
	run := storedWorkerRun(t, worker)
	entry, generation := run.Entry.Entry, run.Ref.Generation()
	if entry != 2 {
		t.Fatalf("the worker's run %+v stands on entry %d, want the seeded 2", run, entry)
	}
	takeTask(t, h, worker.token, "outbox:entry", "the phase's task", entry, generation)
	takeTask(t, h, worker.token, "outbox:wait-time", "the time of the last wait came", 0, generation)

	wait := declareWorkerWait(t, worker, "the remote check")
	if wait.TakenEntry != entry || wait.TakenDelivery != "outbox:wait-time" {
		t.Fatalf("the declaration took entry %d and delivery %q, want entry %d and outbox:wait-time", wait.TakenEntry, wait.TakenDelivery, entry)
	}
	standing := func(after string) {
		t.Helper()
		if stored := storedWorkerRun(t, worker); stored.Wait == nil || stored.Wait.ID != wait.ID || stored.Wait.EndedAt != nil {
			t.Fatalf("%s ended the wait: %+v", after, stored.Wait)
		}
	}

	held := worker.claimNow(t)
	if held.Pending == nil || held.Pending.ID != "outbox:wait-time" {
		t.Fatalf("the claim holds %+v, want the task it took", held.Pending)
	}
	if err := store.Transact(t.Context(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		id, holds, err := engine.WaitHoldsSend(ctx, tx, held, *held.Pending)
		if err != nil || holds {
			return err
		}
		return engine.EndWaitAtSend(ctx, tx, held, *held.Pending, id)
	}); err != nil {
		t.Fatal(err)
	}
	standing("the send of the task the worker took")

	if err := store.Transact(t.Context(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return workflow.StartOrOwe(ctx, tx, record.NewStore(), worker.issue, record.SuperviseRequest{Op: "start", Tree: worker.issue,
			Role: claim.RoleImplementer, Generation: generation, Phase: phase.Implementing, Task: "the phase's task", Entry: entry,
			ResumeTask: true}, time.Now().UTC())
	}); err != nil {
		t.Fatal(err)
	}
	standing("the level resume of the entry the role serves")
}

func TestAWaitDeclaredWhileANewerTaskIsQueuedTakesOnlyTheEntryItsRoleServed(t *testing.T) {
	t.Parallel()
	h, engine, _ := newEntryHarness(t)
	seedIssueAt(t, h, "LEGION-208", phase.Implementing)
	seedEntry(t, h, "LEGION-208", claim.RoleImplementer, 2)
	worker := newLiveClaim(t, h, "LEGION-208", claim.RoleImplementer)
	generation := storedWorkerRun(t, worker).Ref.Generation()
	takeTask(t, h, worker.token, "outbox:entry", "the phase's task", 2, generation)

	if err := store.Transact(t.Context(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return workflow.StartOrOwe(ctx, tx, record.NewStore(), worker.issue, record.SuperviseRequest{Op: "start", Tree: worker.issue,
			Role: claim.RoleImplementer, Generation: generation, Phase: phase.Implementing, Task: "the next entry's task", Entry: 3},
			time.Now().UTC())
	}); err != nil {
		t.Fatal(err)
	}
	row, start := queuedStart(t, h, worker.issue, claim.RoleImplementer)
	queueTask(t, h, worker.token, fmt.Sprintf("outbox:%d", row), start.Task, start.Entry, start.Generation)
	queued := worker.claimNow(t)
	if queued.GivenEntry != 3 || queued.ServingEntry(claim.RoleImplementer) != 2 || queued.Pending == nil || !queued.Pending.ConfirmedAt.IsZero() {
		t.Fatalf("the claim was given entry %d, serves entry %d and holds %+v; want the queued 3 unconfirmed and the served 2: the case's premise",
			queued.GivenEntry, queued.ServingEntry(claim.RoleImplementer), queued.Pending)
	}

	wait := declareWorkerWait(t, worker, "the remote check")
	if wait.TakenEntry != 2 {
		t.Errorf("the declaration took entry %d, want 2, the entry its role served: entry 3 was queued, not taken", wait.TakenEntry)
	}

	var holds bool
	if err := store.Transact(t.Context(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		id, held, err := engine.WaitHoldsSend(ctx, tx, queued, *queued.Pending)
		holds = held
		if err != nil || held || id == "" {
			return err
		}
		return engine.EndWaitAtSend(ctx, tx, queued, *queued.Pending, id)
	}); err != nil {
		t.Fatal(err)
	}
	if holds {
		t.Errorf("the send of the entry-3 task queued before the declaration was held by the wait, want it sent and the wait ended")
	}
	if stored := storedWorkerRun(t, worker); stored.Wait == nil || stored.Wait.ID != wait.ID || stored.Wait.EndedAt == nil ||
		!strings.HasPrefix(stored.Wait.EndCause, "new work") {
		t.Errorf("the wait after the send of new work = %+v, want %s ended by that send", stored.Wait, wait.ID)
	}
}

func TestEachWaitRefusalTheWorkflowDoesNotJudgeLogsOneLine(t *testing.T) {
	t.Parallel()
	h, _, worker := newWaitWorker(t)
	idle := newLiveClaim(t, h, worker.issue, claim.RoleTester)
	plain := newHarness(t)
	alone := newLiveClaim(t, plain, worker.issue, claim.RoleImplementer)
	wake := time.Now().UTC().Add(time.Hour).Format(time.RFC3339)
	const waitRoute, newsRoute = "/legion/v1/claims/wait", "/legion/v1/claims/wait-news"
	for _, tc := range []struct {
		name, route string
		h           *harness
		body        any
		status      int
		token       claim.Token
		names       string
	}{
		{name: "a wake time that is no time", route: waitRoute, h: h, status: http.StatusBadRequest, token: worker.token, names: "code=WAIT_TIME_INVALID",
			body: WaitRequest{ClaimToken: worker.token, SessionID: worker.session, Secret: worker.secret, WaitingOn: "the check", WakeAt: "tomorrow"}},
		{name: "no wake time", route: waitRoute, h: h, status: http.StatusBadRequest, token: worker.token, names: `reason="wakeAt is required"`,
			body: WaitRequest{ClaimToken: worker.token, SessionID: worker.session, Secret: worker.secret, WaitingOn: "the check"}},
		{name: "a wrong secret", route: waitRoute, h: h, status: claim.InvalidSecret.Status, token: worker.token,
			names: `reason="` + claim.InvalidSecret.Message + `"`,
			body:  WaitRequest{ClaimToken: worker.token, SessionID: worker.session, Secret: "wrong", WaitingOn: "the check", WakeAt: wake}},
		{name: "another session", route: waitRoute, h: h, status: claim.SameAgentRefusal.Status, token: worker.token,
			names: `reason="` + claim.SameAgentRefusal.Message + `"`,
			body:  WaitRequest{ClaimToken: worker.token, SessionID: "another-session", Secret: worker.secret, WaitingOn: "the check", WakeAt: wake}},
		{name: "a claim that works no stored run", route: waitRoute, h: h, status: http.StatusConflict, token: idle.token, names: "code=WAIT_NOT_OPEN_PHASE",
			body: WaitRequest{ClaimToken: idle.token, SessionID: idle.session, Secret: idle.secret, WaitingOn: "the check", WakeAt: wake}},
		{name: "a daemon that runs no workflow", route: waitRoute, h: plain, status: http.StatusInternalServerError, token: alone.token,
			names: "code=FACTS_UNAVAILABLE",
			body:  WaitRequest{ClaimToken: alone.token, SessionID: alone.session, Secret: alone.secret, WaitingOn: "the check", WakeAt: wake}},
		{name: "news with a wrong secret", route: newsRoute, h: h, status: claim.InvalidSecret.Status, token: worker.token,
			names: `reason="` + claim.InvalidSecret.Message + `"`,
			body:  WaitNewsRequest{ClaimToken: worker.token, SessionID: worker.session, Secret: "wrong", WaitID: "wait-1"}},
		{name: "news that names no wait", route: newsRoute, h: h, status: http.StatusBadRequest, token: worker.token, names: `reason="waitId is required"`,
			body: WaitNewsRequest{ClaimToken: worker.token, SessionID: worker.session, Secret: worker.secret}},
	} {
		response := tc.h.request(http.MethodPost, tc.route, tc.body, nil)
		if response.Code != tc.status {
			t.Fatalf("%s = %d: %s, want %d", tc.name, response.Code, response.Body, tc.status)
		}
		if lines := tc.h.serverLog.lines(`msg="api: refused a wait request"`, "route="+tc.route+" ", "claim="+string(tc.token)+" ", tc.names); len(lines) != 1 {
			t.Fatalf("%s logged %q, want one line naming %s; the whole log is %s", tc.name, lines, tc.names, tc.h.serverLog.String())
		}
	}
	for _, logged := range []string{h.serverLog.String(), plain.serverLog.String()} {
		if strings.Contains(logged, worker.secret) || strings.Contains(logged, idle.secret) || strings.Contains(logged, alone.secret) {
			t.Fatalf("the log %s carries a claim's secret", logged)
		}
	}
}

func TestEachWaitRefusalTheWorkflowJudgesLogsOneLine(t *testing.T) {
	t.Parallel()
	h, _, worker := newWaitWorker(t)
	const route = "/legion/v1/claims/wait"
	for _, tc := range []struct {
		name, code, waitingOn string
		ahead                 time.Duration
	}{
		{name: "a wake time more than 24 hours away", code: "WAIT_TOO_FAR", waitingOn: "the check", ahead: 25 * time.Hour},
		{name: "no reason", code: "WAIT_TEXT_REQUIRED", waitingOn: "  ", ahead: time.Hour},
	} {
		response := h.request(http.MethodPost, route, WaitRequest{ClaimToken: worker.token, SessionID: worker.session, Secret: worker.secret,
			WaitingOn: tc.waitingOn, WakeAt: time.Now().UTC().Add(tc.ahead).Format(time.RFC3339)}, nil)
		var failure Failure
		if err := json.Unmarshal(response.Body.Bytes(), &failure); err != nil || response.Code != http.StatusBadRequest || failure.Code != tc.code {
			t.Fatalf("%s = %d: %s (%v), want 400 %s", tc.name, response.Code, response.Body, err, tc.code)
		}
		lines := h.serverLog.lines(`msg="api: refused a wait request"`, "route="+route+" ", "claim="+string(worker.token)+" ",
			"status=400 ", "code="+tc.code)
		if len(lines) != 1 || !strings.Contains(lines[0], strconv.Quote(failure.Error)) {
			t.Fatalf("%s logged %q, want one line with code %s and the reason %q; the whole log is %s", tc.name, lines, tc.code,
				failure.Error, h.serverLog.String())
		}
	}
	if stored := storedWorkerRun(t, worker); stored.Wait != nil {
		t.Fatalf("the refused declarations stored the wait %+v, want none", stored.Wait)
	}
}

func requireWaitOnMergeRun(t *testing.T, reader string, view *WaitView, id string, run record.Run) {
	t.Helper()
	want := WaitView{ID: id, Issue: run.Ref.Issue(), Generation: run.Ref.Generation(), Task: run.Ref.Task().String(),
		Kind: record.PlaceMerge, Position: run.Ref.Position(), Attempt: run.Ref.Starts(), Claim: run.Claim}
	if view == nil {
		t.Fatalf("%s names no wait, want %+v", reader, want)
	}
	got := WaitView{ID: view.ID, Issue: view.Issue, Generation: view.Generation, Task: view.Task, Kind: view.Kind,
		Position: view.Position, Attempt: view.Attempt, Claim: view.Claim}
	if got != want {
		t.Fatalf("%s names the wait %+v, want %+v", reader, got, want)
	}
}

func TestAMergersDeclaredWaitIsOnItsMergeRunAndInItsOwedAnswer(t *testing.T) {
	t.Parallel()
	h, _, _ := newEntryHarness(t)
	seedIssueAt(t, h, "LEGION-208", phase.Merging)
	recordPullRequest(t, h, record.PullRequestOpen)
	merger := newLiveClaim(t, h, "LEGION-208", claim.RoleMerger)
	run := storedWorkerRun(t, merger)
	if run.Ref.Kind() != record.PlaceMerge || run.Role != claim.RoleMerger || run.Claim != merger.token ||
		run.Mark != record.RunOpen || run.Wait != nil {
		t.Fatalf("the merger works %+v, want its own open merge run with no wait", run)
	}
	const owes = "the merging phase of LEGION-208"
	if before := merger.owed(t); !before.Owes || before.Work != owes || before.Wait != nil {
		t.Fatalf("the merger is told %+v before it declares, want its merge owed and no wait", before)
	}

	wait := declareWorkerWait(t, merger, "the merge window opens at 09:00 UTC")

	requireWaitOnMergeRun(t, "the declaration's answer", wait, wait.ID, run)
	if wait.WaitingOn != "the merge window opens at 09:00 UTC" || wait.TakenDelivery == "" ||
		wait.TakenDelivery != merger.claimNow(t).Pending.ID {
		t.Fatalf("the declaration's answer %+v lost its text or the merger's confirmed work", wait)
	}
	stored := storedWorkerRun(t, merger)
	if stored.Ref != run.Ref || stored.Claim != merger.token || stored.Wait == nil || stored.Wait.ID != wait.ID ||
		stored.Wait.Session != merger.session || stored.Wait.EndedAt != nil {
		t.Fatalf("the merge run after the declaration is %+v, want the standing wait %s of session %s on %v",
			stored, wait.ID, merger.session, run.Ref)
	}
	owed := merger.owed(t)
	if !owed.Owes || owed.Work != owes {
		t.Fatalf("the waiting merger is told %+v, want its merge still owed", owed)
	}
	requireWaitOnMergeRun(t, "the owed answer", owed.Wait, wait.ID, run)
}
