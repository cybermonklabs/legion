package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const checkoutMismatchHead = "afc27ea4919b09d87d4eded8c9fd40ff2636f666"

func TestTaskLaunchReportsCheckoutMismatchWithoutStartingAProcess(t *testing.T) {
	t.Parallel()
	t.Run("at once", func(t *testing.T) {
		t.Parallel()
		checkMismatchedLaunchEnds(t, true)
	})
	t.Run("once Dispatch serves the end of a launch", func(t *testing.T) {
		t.Parallel()
		checkMismatchedLaunchEnds(t, false)
	})
}

func checkMismatchedLaunchEnds(t *testing.T, servedAtOnce bool) {
	t.Helper()
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	r := newIssueRig(t)
	r.sup.store, r.sup.deps.Store = st, st
	r.sup.deps.Specs = missingTaskCheckoutSpecs{}
	take, err := st.ReserveTaskTake(ctx, custodyTestIssue, "review", 5)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
		t.Fatal(err)
	}
	var mismatchEnds atomic.Int32
	var served atomic.Bool
	served.Store(servedAtOnce)
	var confirmedBinding atomic.Value
	const repo = "acme/widgets"
	const launchPath = "/api/internal/issues/" + custodyTestIssue + "/runs/" + custodyTestAttempt + "/launches/1"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodGet && req.URL.Path == "/api/internal/openapi" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"paths":{"/api/internal/issues/{key}/runs/{run}/reports":{"post":{}}}}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch req.Method + " " + req.URL.Path {
		case "PUT " + launchPath:
			if req.URL.RawQuery != "report_write_route=reports" {
				http.Error(w, "confirmation lacked the durable report route", http.StatusBadRequest)
				return
			}
			var binding report.Binding
			if err := json.NewDecoder(req.Body).Decode(&binding); err != nil || binding.TeamRun != take.TeamRun ||
				binding.Repository != repo || binding.PullRequest != 41 || binding.Revision != checkoutMismatchHead {
				http.Error(w, "confirmation lacked the exact checkout", http.StatusConflict)
				return
			}
			confirmedBinding.Store(binding.BindingID)
			_ = json.NewEncoder(w).Encode(report.Confirmation{
				Placement: &report.Placement{Workspace: "issue", PlaceKey: custodyTestIssue,
					Repository: binding.Repository, Revision: binding.Revision, PullRequest: binding.PullRequest},
				ReportWriteRoute: "reports",
			})
		case "POST " + launchPath + "/end":
			if !served.Load() {
				answerNoRoute(w, req)
				return
			}
			binding, _ := confirmedBinding.Load().(string)
			var stop report.LaunchStop
			if err := json.NewDecoder(req.Body).Decode(&stop); err != nil || stop.State != report.CheckoutMismatch ||
				binding == "" || stop.BindingID != binding {
				http.Error(w, "launch end lacked the checkout mismatch result", http.StatusConflict)
				return
			}
			mismatchEnds.Add(1)
			_ = json.NewEncoder(w).Encode(report.Retirement{Result: report.CheckoutMismatch})
		default:
			http.NotFound(w, req)
		}
	}))
	t.Cleanup(server.Close)
	client := dispatch.New(server.URL, 1, server.Client().Transport)
	w := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: "legion", outbox: &outbox{supervisor: r.sup}, log: quietLogger()}
	snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true,
		PullRequests: []dispatch.WorkflowPull{{Repository: repo, Number: 41, Head: checkoutMismatchHead}},
		Attempts: []dispatch.WorkflowAttempt{{ID: custodyTestAttempt, TaskKey: "review", TeamRun: take.TeamRun,
			Definition: dispatch.WorkflowTask{ID: "review", Role: "reviewer", Repository: repo, PullRequest: 41}, Current: true}},
	}
	slot := dispatch.WorkflowTaskSlot{Key: "review", TeamRun: take.TeamRun, Attempt: custodyTestAttempt, LaunchReady: true, ReadinessRevision: 6}
	startErr := w.launchSelectedTask(ctx, snapshot, slot)
	if !servedAtOnce {
		if !dispatch.NoRoute(startErr) || mismatchEnds.Load() != 0 {
			t.Fatalf("at a Dispatch without the end of a launch, the launch returned %v after %d ends, want its NO_ROUTE and none", startErr, mismatchEnds.Load())
		}
		launch, found, err := st.LatestTaskLaunch(ctx, custodyTestIssue, "review", custodyTestAttempt)
		if err != nil || !found {
			t.Fatalf("read the launch whose end is owed: found %t, %v", found, err)
		}
		if _, err := w.endTaskLaunch(ctx, launch); !dispatch.NoRoute(err) {
			t.Fatalf("the next pass ended the launch with %v, want the NO_ROUTE again", err)
		}
		served.Store(true)
		_, startErr = w.endTaskLaunch(ctx, launch)
	}
	if reported := mismatchEnds.Load(); reported != 1 || startErr != nil {
		t.Fatalf("missing exact checkout reported %d launch ends, launch returned %v", reported, startErr)
	}
	if calls := r.rt.CallsOf("Spawn"); len(calls) != 0 {
		t.Fatalf("the missing checkout started %d processes", len(calls))
	}
	launch, found, err := st.LatestTaskLaunch(ctx, custodyTestIssue, "review", custodyTestAttempt)
	if err != nil || !found || launch.EndedAt == nil || launch.ProcessGeneration != 0 || launch.ProcessLocator != nil {
		t.Fatalf("local custody has no durable no-process end: %+v, %t, %v", launch, found, err)
	}
}

type missingTaskCheckoutSpecs struct{}

func (missingTaskCheckoutSpecs) SpawnSpec(ctx context.Context, _ supervise.Claim) (runtime.SpawnSpec, error) {
	launch, found := taskLaunchFrom(ctx)
	if !found || launch.Placement.Revision != checkoutMismatchHead {
		return runtime.SpawnSpec{}, errors.New("preparation did not receive the confirmed checkout")
	}
	return runtime.SpawnSpec{}, missingCheckoutRevision(checkoutMismatchHead)
}

type missingCheckoutRevision string

func (e missingCheckoutRevision) Error() string {
	return "requested revision is unavailable: " + string(e)
}
func (e missingCheckoutRevision) CheckoutMismatchRevision() string { return string(e) }
