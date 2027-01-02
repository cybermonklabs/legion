package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runreport"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func answerNoRoute(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	answerRefusal(w, http.StatusNotFound, "NO_ROUTE", "no route for "+r.Method+" "+r.URL.Path)
}

func TestNoReaderTakesAMissingRouteForAMissingRow(t *testing.T) {
	t.Parallel()
	const issue, run = "LEGION-1", "00000000-0000-4000-8000-000000000001"
	pool := isolatedOutboxPool(t)
	for _, reader := range []struct {
		name, missing string
		read          func(*testing.T, *dispatch.HTTPClient) error
	}{
		{"the waits on a person", dispatch.IssueNotFound, func(t *testing.T, client *dispatch.HTTPClient) error {
			_, err := currentPersonWaits(t.Context(), client, issue, time.Now())
			return err
		}},
		{"what an architect's exit leaves open", dispatch.IssueNotFound, func(t *testing.T, client *dispatch.HTTPClient) error {
			_, err := (&workflowRuntime{dispatch: client}).exitAwaits(t.Context(), supervise.Claim{Issue: issue})
			return err
		}},
		{"the waits declared for a launch", dispatch.IssueNotFound, func(t *testing.T, client *dispatch.HTTPClient) error {
			_, err := (&workflowRuntime{dispatch: client}).declaredWaitStands(t.Context(), []store.SavedTaskLaunch{{TaskLaunch: claim.TaskLaunch{Issue: issue}}})
			return err
		}},
		{"a wait whose launch Dispatch refused", dispatch.IssueNotFound, func(t *testing.T, client *dispatch.HTTPClient) error {
			return (&outbox{}).refusedTaskWait(t.Context(), issue, run, client)
		}},
		{"the admission of a running issue", dispatch.IssueNotFound, func(t *testing.T, client *dispatch.HTTPClient) error {
			_, err := client.CheckIssueAdmission(t.Context(), issue, 1, "", false)
			return err
		}},
		{"the first start of an architect", dispatch.IssueNotFound, func(t *testing.T, client *dispatch.HTTPClient) error {
			stopped, _, err := firstArchitectAdmissionStopped(t.Context(), client, record.Issue{Key: issue}, time.Now())
			if err == nil && !stopped {
				return errors.New("the architect starts without an answer of Dispatch")
			}
			return err
		}},
		{"the tasks that a project works for another", dispatch.ProjectNotFound, func(t *testing.T, client *dispatch.HTTPClient) error {
			_, err := (&taskIssueQueue{client: client, work: &workflowRuntime{bootStore: &store.Store{}, dispatchProject: "LEGION"}}).outsideGrants(t.Context())
			return err
		}},
		{"the cancel of a report's launch", "RUN_REPORT_NOT_FOUND", func(t *testing.T, client *dispatch.HTTPClient) error {
			return runreport.Cancel(t.Context(), pool, client, record.ReportLaunch{Issue: issue, Run: run, Launch: 1})
		}},
		{"the release of a stopped task", "RUN_REPORT_NOT_FOUND", func(t *testing.T, client *dispatch.HTTPClient) error {
			return (&workflowRuntime{}).releaseTaskGrant(t.Context(), client, dispatch.WorkflowSnapshot{Issue: issue},
				dispatch.WorkflowTaskSlot{Key: "work", Attempt: run}, run, run)
		}},
	} {
		t.Run(reader.name, func(t *testing.T) {
			t.Parallel()
			at := func(answer http.HandlerFunc) *dispatch.HTTPClient {
				server := httptest.NewServer(answer)
				t.Cleanup(server.Close)
				return dispatch.New(server.URL, dispatchtest.Contract, nil)
			}
			if err := reader.read(t, at(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				answerRefusal(w, http.StatusNotFound, reader.missing, "no such row")
			})); err != nil {
				t.Errorf("at a Dispatch without the row: %v, want nothing left to do", err)
			}
			if err := reader.read(t, at(answerNoRoute)); !dispatch.NoRoute(err) {
				t.Errorf("at a Dispatch without the call: %v, want its NO_ROUTE, so the daemon asks again", err)
			}
		})
	}
}

func TestATakeWaitsForADispatchThatServesIt(t *testing.T) {
	t.Parallel()
	for _, take := range []struct {
		name     string
		ordinary bool
	}{{"an ordinary take", true}, {"the return of a failed task", false}} {
		t.Run(take.name, func(t *testing.T) {
			t.Parallel()
			var served atomic.Bool
			g := newHeldReturnRig(t, false, func(take dispatch.TaskTake) (int, any) {
				if !served.Load() {
					return http.StatusNotFound, map[string]string{"code": "NO_ROUTE", "error": "no route for the take"}
				}
				return http.StatusOK, dispatch.TaskGrant{Task: "a", Attempt: heldReturnRepaired, TeamRun: take.TeamRun}
			})
			if take.ordinary {
				if _, err := g.st.ReserveTaskTakeWithBasis(t.Context(), g.source.Issue, "a", 3, `[]`); err != nil {
					t.Fatal(err)
				}
			}
			if err := g.reconcile(g.daemon(nil), g.source); !dispatch.NoRoute(err) {
				t.Errorf("reconcile at a Dispatch without the take = %v, want its NO_ROUTE, so the daemon sends the take again", err)
			}

			served.Store(true)
			if err := g.reconcile(g.daemon(nil), g.source); err != nil {
				t.Fatalf("reconcile once Dispatch serves the take: %v", err)
			}
			sent := g.dispatch.requests()
			if len(sent) != 2 || sent[0].take.RequestID == "" || sent[1].take.RequestID != sent[0].take.RequestID {
				t.Fatalf("Dispatch received %+v, want the same take twice", sent)
			}
			if _, pending, err := g.st.PendingTaskTake(t.Context(), g.source.Issue, "a"); err != nil || pending {
				t.Fatalf("the granted take is pending: %t, error %v", pending, err)
			}
		})
	}
}

func TestAReportsLaunchEndsOnceDispatchServesTheCall(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-209"
	for _, end := range []struct {
		state string
		send  func(context.Context, *store.Pool, dispatch.RunReports, record.ReportLaunch) error
	}{
		{report.LaunchRetired, func(ctx context.Context, pool *store.Pool, client dispatch.RunReports, launch record.ReportLaunch) error {
			_, err := runreport.Retire(ctx, pool, client, launch)
			return err
		}},
		{report.LaunchCancelled, runreport.Cancel},
	} {
		t.Run(end.state, func(t *testing.T) {
			t.Parallel()
			pool, _, _, launch := reportLaunchFixture(t, supervise.Claim{Issue: issue, Role: claim.RoleImplementer,
				Token: mustClaimToken(t, issue, claim.RoleImplementer), Generation: 1, Session: "ses-implementer"})
			var served atomic.Bool
			var ends atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if !served.Load() {
					answerNoRoute(w, r)
					return
				}
				var stop report.LaunchStop
				if err := json.NewDecoder(r.Body).Decode(&stop); err != nil || stop != (report.LaunchStop{State: end.state}) ||
					r.Method != http.MethodPost || r.URL.Path != fmt.Sprintf("/api/internal/issues/%s/runs/%s/launches/%d/end", issue, launch.Run, launch.Launch) {
					t.Errorf("%s %s ended the launch as %+v (%v), want %s", r.Method, r.URL.Path, stop, err, end.state)
				}
				ends.Add(1)
				writeOutsideTaskTestJSON(t, w, report.Retirement{Retired: true})
			}))
			t.Cleanup(server.Close)
			client := dispatch.New(server.URL, dispatchtest.Contract, nil)
			retired := func() (retired bool) {
				t.Helper()
				if err := pool.QueryRow(t.Context(), `select retired from workflow_report_launches where run = $1::uuid and launch = $2`,
					launch.Run, launch.Launch).Scan(&retired); err != nil {
					t.Fatal(err)
				}
				return retired
			}
			for range 2 {
				if err := end.send(t.Context(), pool, client, launch); !dispatch.NoRoute(err) || retired() {
					t.Fatalf("the end at a Dispatch without the call = %v, with the launch retired here = %t; want its NO_ROUTE and a launch that stays", err, retired())
				}
			}
			served.Store(true)
			if err := end.send(t.Context(), pool, client, launch); err != nil || !retired() || ends.Load() != 1 {
				t.Fatalf("the end once Dispatch serves the call = %v, with the launch retired here = %t after %d ends; want it retired by one", err, retired(), ends.Load())
			}
		})
	}
}

func TestTheBootWaitsForADispatchThatServesItsListing(t *testing.T) {
	t.Parallel()
	const listed = "CAPTURE-1"
	pool := isolatedOutboxPool(t)
	if _, err := pool.Exec(t.Context(), `insert into dispatch_issue_refills (project) values ('CAPTURE')`); err != nil {
		t.Fatal(err)
	}
	serve := (&copyBoard{listing: []map[string]any{boardSummary(listed, "backlog", 8, nil, "A")}}).serve(t)
	var listings atomic.Int64
	w := bootRuntimeOn(t, pool, func(rw http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/api/v2/issues" && listings.Add(1) == 1 {
			answerNoRoute(rw, r)
			return
		}
		serve(rw, r)
	})
	w.taskIssues = &taskIssueQueue{work: w}

	if err := w.admitAtBoot(t.Context(), quietLogger(), admissionReconcileBound); err != nil {
		t.Fatalf("the boot after one NO_ROUTE: %v, want it to list the issues again", err)
	}
	if seen := rowCount(t, w, fmt.Sprintf(`select count(*) from dispatch_issues where key = '%s'`, listed)); listings.Load() < 2 || seen != 1 {
		t.Fatalf("the boot listed %d times and its copy holds %s %d times, want a second listing and one row", listings.Load(), listed, seen)
	}
}
