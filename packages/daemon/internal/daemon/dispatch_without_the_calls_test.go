package daemon

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runreport"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func answerNoRoute(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(http.StatusNotFound)
	fmt.Fprintf(w, `{"status":404,"code":"NO_ROUTE","error":"no route for %s %s"}`, r.Method, r.URL.Path)
}

// captureRuntimeAtAnOlderDispatch makes a daemon with four waiting roots, whose Dispatch has none of the calls
// under /api/internal while older holds.
func captureRuntimeAtAnOlderDispatch(t *testing.T, older *atomic.Bool) *workflowRuntime {
	t.Helper()
	newer := captureDispatch(t, func(w http.ResponseWriter, r *http.Request) {
		writeFixtureWork(t, w, r, captureOrder(7, captureStored))
	})
	return captureRuntimeAt(t, func(w http.ResponseWriter, r *http.Request) {
		if older.Load() && strings.HasPrefix(r.URL.Path, "/api/internal/") {
			answerNoRoute(w, r)
			return
		}
		newer(w, r)
	})
}

func requireEachRootKept(t *testing.T, w *workflowRuntime, when string, holders []string) {
	t.Helper()
	held, line := slotHolders(t, w.pool), startingLine(t, w)
	if !slices.Equal(held, holders) {
		t.Fatalf("the slots %s are held by %v, want %v as before", when, held, holders)
	}
	kept := slices.Sorted(slices.Values(append(slices.Clone(line), held...)))
	if want := slices.Sorted(slices.Values(captureStored)); !slices.Equal(kept, want) {
		t.Fatalf("the line %s is %v beside the slots of %v, want each of %v kept", when, line, held, want)
	}
}

func TestADaemonThatStartsAtADispatchWithoutItsCallsKeepsEachWaitingIssue(t *testing.T) {
	t.Parallel()
	var older atomic.Bool
	older.Store(true)
	w := captureRuntimeAtAnOlderDispatch(t, &older)
	storeCaptureOrder(t, w, 7, captureStored)

	if err := w.reconcileTaskAdmissionAtBoot(t.Context()); !dispatch.NoRouteAtV2(err) {
		t.Fatalf("the boot's reconcile = %v, want the NO_ROUTE answer, so the boot is tried again", err)
	}
	requireEachRootKept(t, w, "after the boot", nil)

	older.Store(false)
	if err := w.reconcileTaskAdmissionAtBoot(t.Context()); err != nil {
		t.Fatalf("the next boot, once Dispatch serves the calls: %v", err)
	}
	requireCaptureLine(t, w, "after the next boot", captureStored)
}

func TestARunningDaemonWhoseDispatchLosesItsCallsKeepsEachWaitingIssue(t *testing.T) {
	t.Parallel()
	var older atomic.Bool
	w := captureRuntimeAtAnOlderDispatch(t, &older)
	if err := w.reconcileTaskAdmissionAtBoot(t.Context()); err != nil {
		t.Fatalf("the boot's reconcile: %v", err)
	}
	queue, err := newTaskIssueQueue(w, w.dispatch.(dispatch.TaskIssueClient), func(context.Context, dispatch.WorkflowSnapshot) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	holders := slotHolders(t, w.pool)
	change := func(issue, kind string, event int64) error {
		t.Helper()
		done := make(chan error, 1)
		if !queue.offer(t.Context(), intake.IssueHint{Issue: issue, Kind: kind, Event: event, Reload: true}, func(err error) { done <- err }) {
			t.Fatalf("the queue refused the change of %s", issue)
		}
		return testwait.ReceiveWithin(t, taskCutoverObservation, "the change", "reconcile "+issue, done)
	}

	older.Store(true)
	for i, root := range captureStored {
		for j, kind := range []string{report.TaskDependencyChangedEvent, "issue.updated"} {
			if err := change(root, kind, int64(10*i+j+1)); !dispatch.NoRouteAtV2(err) {
				t.Errorf("the change %s of %s = %v, want the NO_ROUTE answer, so it is read again", kind, root, err)
			}
		}
	}
	requireEachRootKept(t, w, "while Dispatch lacks the calls", holders)

	older.Store(false)
	for i, root := range captureStored {
		if err := change(root, report.TaskDependencyChangedEvent, int64(100+i)); err != nil {
			t.Errorf("the change of %s once Dispatch serves the calls: %v", root, err)
		}
	}
	requireCaptureLine(t, w, "once Dispatch serves the calls again", captureStored)
}

func TestADispatchWithoutACallIsNoDispatchWithoutTheRow(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-1"
	pool := isolatedOutboxPool(t)
	readers := []struct {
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
		{"the tasks other teams hold", dispatch.ProjectNotFound, func(t *testing.T, client *dispatch.HTTPClient) error {
			_, err := (&taskIssueQueue{client: client, work: &workflowRuntime{bootStore: &store.Store{}, dispatchProject: "LEGION"}}).outsideGrants(t.Context())
			return err
		}},
		{"the cancel of a report's launch", "RUN_REPORT_NOT_FOUND", func(t *testing.T, client *dispatch.HTTPClient) error {
			return runreport.Cancel(t.Context(), pool, client, record.ReportLaunch{Issue: issue, Run: "00000000-0000-4000-8000-000000000001", Launch: 1})
		}},
	}
	for _, reader := range readers {
		t.Run(reader.name, func(t *testing.T) {
			t.Parallel()
			at := func(answer http.HandlerFunc) *dispatch.HTTPClient {
				server := httptest.NewServer(answer)
				t.Cleanup(server.Close)
				return dispatch.New(server.URL, dispatchtest.Contract, nil)
			}
			if err := reader.read(t, at(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/problem+json")
				w.WriteHeader(http.StatusNotFound)
				fmt.Fprintf(w, `{"status":404,"code":%q,"error":"no such row"}`, reader.missing)
			})); err != nil {
				t.Errorf("at a Dispatch without the row: %v, want nothing left to do", err)
			}
			if err := reader.read(t, at(answerNoRoute)); !dispatch.NoRouteAtV2(err) {
				t.Errorf("at a Dispatch without the call: %v, want the NO_ROUTE answer, so the daemon reads again", err)
			}
		})
	}
}
