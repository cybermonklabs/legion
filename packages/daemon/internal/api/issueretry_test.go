package api

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

func stoppedPodsHarness(t *testing.T, edit ...func(*Options)) (*harness, *[]string) {
	t.Helper()
	h := newHarness(t)
	woken := &[]string{}
	opts := Options{
		Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, DispatchProject: testDispatchProject,
		OperatorToken: testOperatorToken, Controller: h.store, Pool: h.store.Pool(), Record: record.NewStore(),
		Releaser: h.runtime, Trees: h.store, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		WakeTaskIssue: func(_ context.Context, issue string) error { *woken = append(*woken, issue); return nil },
	}
	for _, change := range edit {
		change(&opts)
	}
	h.handler = NewServer("127.0.0.1", 8437, opts).Handler
	for key, project := range map[string]string{"LEGION-209": testDispatchProject, "LEGION-210": testDispatchProject, "OTHER-7": "OTHER"} {
		if _, err := h.store.Pool().Exec(h.ctx, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
			values ($1, $1, $2, 'a stopped pod', 'implementing', 1, 'in_progress', $1, 0)`, key, project); err != nil {
			t.Fatal(err)
		}
		stopPodOf(t, h, key)
	}
	return h, woken
}

func stopPodOf(t *testing.T, h *harness, issue string) {
	t.Helper()
	if err := store.Transact(h.ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return record.StopPodTries(ctx, tx, issue, time.Now().Add(time.Minute))
	}); err != nil {
		t.Fatal(err)
	}
}

func podsStopped(t *testing.T, h *harness) []string {
	t.Helper()
	var stopped []string
	if err := store.Transact(h.ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		stopped = nil
		for _, key := range []string{"LEGION-209", "LEGION-210", "OTHER-7"} {
			if held, err := record.PodTriesStopped(ctx, tx, key); err != nil {
				return err
			} else if held {
				stopped = append(stopped, key)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return stopped
}

func askIssueRetry(h *harness, req IssueRetryRequest) *httptest.ResponseRecorder {
	h.t.Helper()
	return h.request(http.MethodPost, issueRetryPath, req, nil)
}

func TestTheControllerLetsTheTriesOfOneIssueOrOfAllItsIssuesGoOn(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		req        IssueRetryRequest
		goOn, stay []string
	}{
		{"one issue", IssueRetryRequest{Issue: "LEGION-209"}, []string{"LEGION-209"}, []string{"LEGION-210", "OTHER-7"}},
		{"all", IssueRetryRequest{All: true}, []string{"LEGION-209", "LEGION-210"}, []string{"OTHER-7"}},
		{"an issue that is not stopped", IssueRetryRequest{Issue: "LEGION-211"}, []string{}, []string{"LEGION-209", "LEGION-210", "OTHER-7"}},
		{"an issue of another project", IssueRetryRequest{Issue: "OTHER-7"}, []string{}, []string{"LEGION-209", "LEGION-210", "OTHER-7"}},
	} {
		for _, actor := range []struct {
			name  string
			grant func(*harness) string
		}{
			{"controller", (*harness).controllerSession},
			{"operator", func(h *harness) string { return controllerGrant(h.t, h).GrantID }},
		} {
			t.Run(tc.name+"/"+actor.name, func(t *testing.T) {
				t.Parallel()
				h, woken := stoppedPodsHarness(t)
				req := tc.req
				req.GrantID = actor.grant(h)

				recorder := askIssueRetry(h, req)

				if recorder.Code != http.StatusOK {
					t.Fatalf("the retry = %d, want 200; body %s", recorder.Code, recorder.Body)
				}
				var got IssueRetryResponse
				decodeInto(t, recorder, &got)
				if got.Issues == nil || !slices.Equal(got.Issues, tc.goOn) {
					t.Errorf("the answer names %#v, want %v", got.Issues, tc.goOn)
				}
				if stopped := podsStopped(t, h); !slices.Equal(stopped, tc.stay) {
					t.Errorf("%v stay stopped, want %v", stopped, tc.stay)
				}
				if !slices.Equal(*woken, tc.goOn) {
					t.Errorf("the tasks of %v were read again, want those of %v", *woken, tc.goOn)
				}
			})
		}
	}
}

func TestARetryOfAllIssuesEndsWellBesideATransactionThatLetsThemGoOnInTheOtherOrder(t *testing.T) {
	t.Parallel()
	h, _ := stoppedPodsHarness(t)
	retryAll := IssueRetryRequest{GrantID: controllerGrant(t, h).GrantID, All: true}
	answer := make(chan *httptest.ResponseRecorder, 1)
	if err := store.Transact(h.ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := record.ForgetPodFailures(ctx, tx, "LEGION-210"); err != nil {
			return err
		}
		var holder int32
		if err := tx.QueryRow(ctx, `select pg_backend_pid()`).Scan(&holder); err != nil {
			return err
		}
		go func() { answer <- h.requestUnsettled(http.MethodPost, issueRetryPath, retryAll, nil) }()
		testwait.Eventually(t, "the retry of all issues to wait for LEGION-210", func() bool {
			var waits bool
			err := h.store.Pool().QueryRow(h.ctx, `select exists (select 1 from pg_stat_activity where $1 = any(pg_blocking_pids(pid)))`, holder).Scan(&waits)
			return err == nil && waits
		})
		return record.ForgetPodFailures(ctx, tx, "LEGION-209")
	}); err != nil {
		t.Errorf("the transaction that lets LEGION-210 and then LEGION-209 go on failed beside a retry of all: %v", err)
	}

	recorder := testwait.Receive(t, "the answer of the retry of all issues", answer)

	if recorder.Code != http.StatusOK {
		t.Errorf("the retry of all beside that transaction = %d, want 200; body %s", recorder.Code, recorder.Body)
	}
	if stopped := podsStopped(t, h); !slices.Equal(stopped, []string{"OTHER-7"}) {
		t.Errorf("%v stay stopped, want OTHER-7 alone", stopped)
	}
}

func TestARetryOfAllIssuesThatFailsInTheMiddleKeepsTheIssuesBeforeItAndTheNextRetryDoesTheRest(t *testing.T) {
	t.Parallel()
	h, woken := stoppedPodsHarness(t)
	exec := func(sql string) {
		t.Helper()
		if _, err := h.store.Pool().Exec(h.ctx, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	exec(`create function refuse_pod_count() returns trigger language plpgsql as $$ begin raise exception 'the count of % is refused', new.event_id; end $$`)
	exec(`create trigger refuse_pod_count before insert on processed_events for each row
		when (new.source = 'pod-count-since' and new.event_id = 'LEGION-210') execute function refuse_pod_count()`)

	refused(t, askIssueRetry(h, IssueRetryRequest{GrantID: controllerGrant(t, h).GrantID, All: true}), http.StatusInternalServerError, "RETRY_FAILED")

	if stopped := podsStopped(t, h); !slices.Equal(stopped, []string{"LEGION-210", "OTHER-7"}) {
		t.Errorf("after the retry that failed at LEGION-210 %v are stopped, want LEGION-210 and OTHER-7", stopped)
	}
	if !slices.Equal(*woken, []string{"LEGION-209"}) {
		t.Errorf("the tasks of %v were read again, want those of LEGION-209", *woken)
	}

	exec(`drop trigger refuse_pod_count on processed_events`)
	recorder := askIssueRetry(h, IssueRetryRequest{GrantID: controllerGrant(t, h).GrantID, All: true})

	if recorder.Code != http.StatusOK {
		t.Fatalf("the second retry = %d, want 200; body %s", recorder.Code, recorder.Body)
	}
	var got IssueRetryResponse
	decodeInto(t, recorder, &got)
	if !slices.Equal(got.Issues, []string{"LEGION-210"}) || !slices.Equal(*woken, []string{"LEGION-209", "LEGION-210"}) {
		t.Errorf("the second retry names %v and the tasks of %v were read again, want LEGION-210 and then those of both", got.Issues, *woken)
	}
	if stopped := podsStopped(t, h); !slices.Equal(stopped, []string{"OTHER-7"}) {
		t.Errorf("%v stay stopped, want OTHER-7 alone", stopped)
	}
}

func TestARetryOfIssuesNeedsAControllerGrantAndOneIssueOrAll(t *testing.T) {
	t.Parallel()
	h, _ := stoppedPodsHarness(t)
	token, _ := h.launchIn("LEGION-208", "LEGION-212", claim.RoleImplementer)
	registered := h.registered(h.bootToken(token), "ses_implementer")
	var worker GrantResponse
	decodeInto(t, h.request(http.MethodPost, "/legion/v1/grants", GrantRequest{
		SessionID: "ses_implementer", Secret: registered.Secret, Tree: "LEGION-208", Issue: "LEGION-212",
	}, nil), &worker)
	controller := controllerGrant(t, h).GrantID

	refused(t, askIssueRetry(h, IssueRetryRequest{GrantID: worker.GrantID, All: true}), http.StatusForbidden, "CONTROLLER_REQUIRED")
	refused(t, askIssueRetry(h, IssueRetryRequest{GrantID: controller}), http.StatusBadRequest, "ISSUE_REQUIRED")
	refused(t, askIssueRetry(h, IssueRetryRequest{GrantID: controller, Issue: "LEGION-209", All: true}), http.StatusBadRequest, "ISSUE_REQUIRED")
	refused(t, askIssueRetry(h, IssueRetryRequest{GrantID: controller, Issue: "legion-209"}), http.StatusBadRequest, "INVALID_ISSUE")
	if stopped := podsStopped(t, h); len(stopped) != 3 {
		t.Errorf("after the refused retries only %v are stopped, want all three", stopped)
	}
}

func TestARetryOfOneAgentLetsTheTriesOfItsIssueGoOn(t *testing.T) {
	t.Parallel()
	for _, by := range []string{"the controller", "a person"} {
		t.Run(by, func(t *testing.T) {
			t.Parallel()
			h, _ := stoppedPodsHarness(t)
			token, _ := h.launchIn("LEGION-209", "LEGION-209", claim.RoleImplementer)
			h.registered(h.bootToken(token), "ses_implementer")
			stopPodOf(t, h, "LEGION-209")

			var recorder *httptest.ResponseRecorder
			if by == "a person" {
				recorder = h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/retry", nil)
			} else {
				recorder = h.request(http.MethodPost, "/legion/v1/agents/retry",
					ClaimRequest{GrantID: controllerGrant(t, h).GrantID, Issue: "LEGION-209", Role: string(claim.RoleImplementer)}, nil)
			}

			if stopped := podsStopped(t, h); slices.Contains(stopped, "LEGION-209") {
				t.Errorf("after the retry of an agent by %s (%d %s) %v are stopped, want LEGION-209 to go on", by, recorder.Code, recorder.Body, stopped)
			}
		})
	}
}
