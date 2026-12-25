package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

func TestProductionOutsideTaskUsesExecutingAdmission(t *testing.T) {
	t.Parallel()
	const teamIssue = "LEGION-209"
	const sourceIssue = "LEGION-210"
	const attemptID = "5a78e32f-ff9c-40b2-a9df-3ab4b0dc6dda"
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	rig := newIssueRig(t)
	rig.sup.store, rig.sup.deps.Store = st, st
	if _, err := st.Pool().Exec(ctx, `insert into slots (issue, index, admitted_at) values ($1, 0, now())`, teamIssue); err != nil {
		t.Fatal(err)
	}
	team, err := st.ReserveTaskTake(ctx, teamIssue, "@plan", 1)
	if err != nil {
		t.Fatal(err)
	}
	teamJSON := fmt.Sprintf(`{"issue":"LEGION-209","project":"LEGION","open":true,"labeled":true,"status":"in_progress",
		"plan_task":{"id":"@plan","key":"@plan","attempt":"plan-attempt","team_run":%[1]q},
		"attempts":[{"id":"plan-attempt","task":"@plan","task_key":"@plan","team_project":"LEGION","team_issue":"LEGION-209","team_run":%[1]q,"current":true}]}`, team.TeamRun)
	sourceJSON := fmt.Sprintf(`{"issue":"LEGION-210","project":"LEGION","open":true,"status":"backlog","approval":{"required":true,"approved":false},
		"repository":"example/project","plan":{"tasks":[{"id":"build","role":"implementer"}]},
		"tasks":[{"id":"build","key":"build","role":"implementer","attempt":%[2]q,"team_run":%[1]q,"readiness_revision":7,"launch_ready":true}],
		"attempts":[{"id":%[2]q,"task":"build","task_key":"build","team_project":"LEGION","team_issue":"LEGION-209","team_run":%[1]q,"current":true,"definition":{"id":"build","role":"implementer"}}]}`, team.TeamRun, attemptID)
	var source dispatch.WorkflowSnapshot
	if err := json.Unmarshal([]byte(sourceJSON), &source); err != nil {
		t.Fatal(err)
	}
	var confirmed, closed, opened atomic.Int32
	var teamStopped atomic.Bool
	endedAt := time.Now()
	const releaseID = "77db4b32-2710-4b61-8a0f-cdbdc1ee6363"
	scope := &outsideScopeFixture{Runtime: rig.rt}
	rig.sup.deps.Runtime = scope
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v2/issues/LEGION-209/workflow":
			body := teamJSON
			if teamStopped.Load() {
				body = strings.ReplaceAll(body, `"status":"in_progress"`, `"status":"backlog"`)
			}
			_, _ = fmt.Fprint(w, body)
		case "PUT /api/v2/issues/LEGION-210/runs/" + attemptID + "/launches/1":
			var binding report.Binding
			if err := json.NewDecoder(r.Body).Decode(&binding); err != nil || binding.TeamRun != team.TeamRun || binding.ReadinessRevision != 7 || binding.BindingID == "" {
				t.Errorf("confirmation = %+v, %v", binding, err)
				w.WriteHeader(http.StatusConflict)
				return
			}
			confirmed.Add(1)
			_ = json.NewEncoder(w).Encode(report.Confirmation{Placement: &report.Placement{Repository: "example/project", Workspace: "issue", PlaceKey: sourceIssue}})
		case "POST /api/v2/issues/LEGION-210/tasks/build/release/close":
			var request dispatch.TaskReleaseClose
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil || request.TeamRun != team.TeamRun || request.Attempt != attemptID || !teamStopped.Load() {
				t.Errorf("closed the wrong task custody: %+v, %v", request, err)
				w.WriteHeader(http.StatusConflict)
				return
			}
			closed.Add(1)
			writeOutsideTaskTestJSON(t, w, dispatch.TaskRelease{Task: "build", ReleaseID: releaseID, ClosedAt: &endedAt,
				Launches: []dispatch.TaskLaunchEnd{{Attempt: attemptID, Number: 1}}})
		case "POST /api/v2/issues/LEGION-210/tasks/build/release/open":
			var request dispatch.TaskReleaseOpen
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil || request.TeamRun != team.TeamRun || request.ReleaseID != releaseID ||
				len(request.Ended) != 1 || request.Ended[0] != (dispatch.TaskLaunchEnd{Attempt: attemptID, Number: 1}) {
				t.Errorf("opened with the wrong stop proof: %+v, %v", request, err)
				w.WriteHeader(http.StatusConflict)
				return
			}
			opened.Add(1)
			writeOutsideTaskTestJSON(t, w, dispatch.TaskRelease{Task: "build", ReleaseID: releaseID})
		default:
			t.Errorf("unexpected Dispatch request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	client := dispatch.New(server.URL, 1, server.Client().Transport)
	work := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: "legion", outbox: &outbox{supervisor: rig.sup}, log: quietLogger()}
	for range 2 {
		if err := work.applyTaskSnapshot(ctx, source, client, nil); err != nil {
			t.Fatal(err)
		}
	}
	spawned := rig.rt.CallsOf("Spawn")
	if len(spawned) != 1 || confirmed.Load() < 2 {
		t.Fatalf("backlogged source: %d processes, %d confirmations, want one process confirmed before spawn", len(spawned), confirmed.Load())
	}
	if issue, _ := spawned[0].Spec.Claim.Issue(); issue != teamIssue {
		t.Fatalf("physical claim %s must belong to the executing team %s", spawned[0].Spec.Claim, teamIssue)
	}
	launch, found, err := st.LatestTaskLaunch(ctx, sourceIssue, "build", attemptID)
	if err != nil || !found || launch.TaskLaunch != (claim.TaskLaunch{Issue: sourceIssue, Task: "build", Attempt: attemptID, Launch: 1}) || launch.ProcessGeneration == 0 {
		t.Fatalf("original launch = %+v, %t, %v", launch, found, err)
	}
	if closed.Load() != 0 || opened.Load() != 0 || len(rig.rt.CallsOf("Suspend")) != 0 {
		t.Fatal("source backlog released the executing team's process")
	}
	wrongScope := errors.New("the task's detached scope has not ended")
	scope.prove = func(_ context.Context, loc runtime.Locator, generation uint64) error {
		if loc.Claim != launch.Claim || generation != launch.ProcessGeneration || closed.Load() == 0 {
			t.Fatalf("stop targeted %s/%d before closing exact custody", loc.Claim, generation)
		}
		return wrongScope
	}
	teamStopped.Store(true)
	if err := work.applyTaskSnapshot(ctx, source, client, nil); !errors.Is(err, wrongScope) || closed.Load() != 1 || opened.Load() != 0 {
		t.Fatalf("unproved scope returned %v with %d closes and %d opens", err, closed.Load(), opened.Load())
	}
	scope.prove = func(ctx context.Context, loc runtime.Locator, generation uint64) error {
		if loc.Claim != launch.Claim || generation != launch.ProcessGeneration {
			t.Fatalf("retry targeted a different generation: %s/%d", loc.Claim, generation)
		}
		return rig.rt.Suspend(ctx, loc)
	}
	if err := work.applyTaskSnapshot(ctx, source, client, nil); err != nil || opened.Load() != 1 {
		t.Fatalf("proved scope returned %v with %d opens", err, opened.Load())
	}
	var sourceAdmitted bool
	if err := st.Pool().QueryRow(ctx, `select exists (select 1 from slots where issue = $1)`, sourceIssue).Scan(&sourceAdmitted); err != nil || sourceAdmitted {
		t.Fatalf("source admission = %v, %v", sourceAdmitted, err)
	}
}

type outsideScopeFixture struct {
	runtime.Runtime
	prove func(context.Context, runtime.Locator, uint64) error
}

func (r *outsideScopeFixture) StopTaskScope(ctx context.Context, loc runtime.Locator, generation uint64) error {
	return r.prove(ctx, loc, generation)
}
