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

	"github.com/sjawhar/legion/daemon/internal/core/taskgraph"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const checkoutMismatchHead = "afc27ea4919b09d87d4eded8c9fd40ff2636f666"

func TestTaskLaunchReportsCheckoutMismatchWithoutStartingAProcess(t *testing.T) {
	t.Parallel()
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
	var confirmedBinding atomic.Value
	const repo = "acme/widgets"
	const launchPath = "/api/v2/issues/" + custodyTestIssue + "/runs/" + custodyTestAttempt + "/launches/1"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodGet && req.URL.Path == "/api/v2/openapi" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"paths":{"/api/v2/issues/{key}/runs/{run}/reports":{"put":{}}}}`))
			return
		}
		if req.URL.Path != launchPath {
			http.NotFound(w, req)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch req.Method {
		case http.MethodPut:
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
		case http.MethodDelete:
			binding, _ := confirmedBinding.Load().(string)
			if req.URL.Query().Get("result") != "checkout_mismatch" || binding == "" || req.Header.Get("X-Dispatch-Task-Binding") != binding {
				http.Error(w, "launch end lacked the checkout mismatch result", http.StatusConflict)
				return
			}
			mismatchEnds.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]string{"result": "checkout_mismatch"})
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

func TestRetrospectiveCheckoutRefusalKeepsTheLaunch(t *testing.T) {
	t.Parallel()
	const squash = "6d4bc89f6daa36c72bcc929281ff60775b089f75"
	place := report.Placement{Workspace: "issue", Revision: squash}
	spec := taskLaunchSpec{Placement: place, RetroWorktree: runtime.TaskWorktree{
		Name: "legion/LEGION-42.retro", Revision: checkoutMismatchHead, RequireBase: true,
	}}
	s := taskStart{
		w:         &workflowRuntime{},
		confirmed: report.Confirmation{Placement: &place},
	}
	missing := missingCheckoutRevision(checkoutMismatchHead)
	for _, tc := range []struct {
		name string
		err  error
		want taskgraph.StartStep
	}{
		{"missing original input", missing, taskgraph.StartStep{Do: taskgraph.StartWaits, Missing: taskgraph.MissingCheckout}},
		{"unproved process scope", errors.Join(missing, runtime.ErrPreparedCheckoutNeedsScopeProof), taskgraph.StartStep{Do: taskgraph.ReturnFailure}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			facts := taskgraph.StartFacts{
				Left:    taskgraph.StartLeft{Settled: true},
				Launch:  taskgraph.StartLaunch{Number: 1},
				Worker:  taskgraph.StartWorker{State: taskgraph.WorkerQueued},
				Failure: s.failureOf(spec, tc.err),
			}
			if got := taskgraph.NextStart(facts); got != tc.want {
				t.Fatalf("after %v: next start step = %+v, want %+v", tc.err, got, tc.want)
			}
		})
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
