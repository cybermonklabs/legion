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
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

const checkoutMismatchHead = "afc27ea4919b09d87d4eded8c9fd40ff2636f666"

func TestTaskLaunchReportsCheckoutMismatchWithoutStartingAProcess(t *testing.T) {
	t.Parallel()
	checkTaskLaunchSetupFailure(t, report.CheckoutMismatch, missingCheckoutRevision(checkoutMismatchHead))
}

func TestR44TaskLaunchReportsWorkspaceUnopenableWithoutStartingAProcess(t *testing.T) {
	t.Parallel()
	checkTaskLaunchSetupFailure(t, report.WorkspaceUnopenable, workspace.ErrWorkspaceUnopenable)
}

func checkTaskLaunchSetupFailure(t *testing.T, result string, failure error) {
	t.Helper()
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	r := newIssueRig(t)
	r.sup.store, r.sup.deps.Store = st, st
	r.sup.deps.Specs = missingTaskCheckoutSpecs{failure: failure}
	take, err := st.ReserveTaskTake(ctx, custodyTestIssue, "review", 5)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
		t.Fatal(err)
	}
	var mismatchEnds atomic.Int32
	var confirmedBinding atomic.Value
	var firstResult atomic.Pointer[string]
	const repo = "acme/widgets"
	const launchPath = "/api/v2/issues/" + custodyTestIssue + "/runs/" + custodyTestAttempt + "/launches/1"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path != launchPath {
			http.NotFound(w, req)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch req.Method {
		case http.MethodPut:
			var binding report.Binding
			if err := json.NewDecoder(req.Body).Decode(&binding); err != nil || binding.TeamRun != take.TeamRun ||
				binding.Repository != repo || binding.PullRequest != 41 || binding.Revision != checkoutMismatchHead {
				http.Error(w, "confirmation lacked the exact checkout", http.StatusConflict)
				return
			}
			confirmedBinding.Store(binding.BindingID)
			_ = json.NewEncoder(w).Encode(report.Confirmation{Placement: &report.Placement{Workspace: "issue", PlaceKey: custodyTestIssue,
				Repository: binding.Repository, Revision: binding.Revision, PullRequest: binding.PullRequest}})
		case http.MethodDelete:
			got := req.URL.Query().Get("result")
			firstResult.CompareAndSwap(nil, &got)
			binding, _ := confirmedBinding.Load().(string)
			if req.URL.Query().Get("result") != result || binding == "" || req.Header.Get("X-Dispatch-Task-Binding") != binding {
				http.Error(w, "launch end lacked the bound setup result "+result, http.StatusConflict)
				return
			}
			mismatchEnds.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]string{"result": result})
		default:
			http.NotFound(w, req)
		}
	}))
	t.Cleanup(server.Close)
	client := dispatch.New(server.URL, 1, server.Client().Transport)
	w := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: "legion", outbox: &outbox{supervisor: r.sup}}
	snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true,
		PullRequests: []dispatch.WorkflowPull{{Repository: repo, Number: 41, Head: checkoutMismatchHead}},
		Attempts: []dispatch.WorkflowAttempt{{ID: custodyTestAttempt, TaskKey: "review", TeamRun: take.TeamRun,
			Definition: dispatch.WorkflowTask{ID: "review", Role: "reviewer", Repository: repo, PullRequest: 41}, Current: true}},
	}
	slot := dispatch.WorkflowTaskSlot{Key: "review", TeamRun: take.TeamRun, Attempt: custodyTestAttempt, LaunchReady: true, ReadinessRevision: 6}
	startErr := w.launchSelectedTask(ctx, snapshot, slot)
	got := firstResult.Load()
	if got == nil {
		t.Fatalf("the runtime did not send a first launch-end request: %v", startErr)
	}
	if *got != result {
		t.Fatalf("first launch end sent %q, want %q", *got, result)
	}
	if reported := mismatchEnds.Load(); reported != 1 || startErr != nil {
		t.Fatalf("missing exact checkout reported %d launch ends, launch returned %v", reported, startErr)
	}
	if calls := r.rt.CallsOf("Spawn"); len(calls) != 0 {
		t.Fatalf("the missing checkout started %d processes", len(calls))
	}
	launch, found, err := st.LatestTaskLaunch(ctx, custodyTestIssue, "review", custodyTestAttempt)
	if err != nil || !found || launch.EndedAt == nil || launch.ProcessGeneration != 0 || launch.ProcessLocator != nil || launch.EndResult != result {
		t.Fatalf("local custody has no durable no-process end: %+v, %t, %v", launch, found, err)
	}
	state, found, err := st.ReadClaim(ctx, launch.Claim)
	if err != nil || !found || state.State != supervise.StateQueued || state.Budgets.LaunchFailures != 0 {
		t.Errorf("setup refusal left claim state %s, launch failures %d, found %t, err %v; want a retryable uncharged claim", state.State, state.Budgets.LaunchFailures, found, err)
	}
}

type missingTaskCheckoutSpecs struct{ failure error }

func (s missingTaskCheckoutSpecs) SpawnSpec(ctx context.Context, _ supervise.Claim) (runtime.SpawnSpec, error) {
	launch, found := taskLaunchFrom(ctx)
	if !found || launch.Placement.Revision != checkoutMismatchHead {
		return runtime.SpawnSpec{}, errors.New("preparation did not receive the confirmed checkout")
	}
	return runtime.SpawnSpec{}, s.failure
}

type missingCheckoutRevision string

func (e missingCheckoutRevision) Error() string {
	return "requested revision is unavailable: " + string(e)
}
func (e missingCheckoutRevision) CheckoutMismatchRevision() string { return string(e) }
