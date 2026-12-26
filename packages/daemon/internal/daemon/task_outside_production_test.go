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

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func TestProductionOutsideTaskUsesExecutingAdmission(t *testing.T) {
	t.Parallel()
	t.Run("a snapshot leaves a stopped task closed", func(t *testing.T) { checkProductionOutsideTaskRelease(t, false) })
	t.Run("the recorded lifecycle action resumes its own close", func(t *testing.T) { checkProductionOutsideTaskRelease(t, true) })
}

func checkProductionOutsideTaskRelease(t *testing.T, lifecycle bool) {
	t.Helper()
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
	var releaseID atomic.Pointer[string]
	suspension := record.IssueSuspend{Tree: teamIssue, Generation: 1, TreeGeneration: 1}
	row, err := record.NewOutboxRow(teamIssue, suspension, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		row.ID, err = record.NewStore().EnqueueID(ctx, tx, row)
		return err
	}); err != nil {
		t.Fatal(err)
	}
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
		case "GET /api/v2/issues/LEGION-210/workflow":
			current := source
			current.Tasks = append([]dispatch.WorkflowTaskSlot{}, source.Tasks...)
			if id := releaseID.Load(); id != nil {
				current.Tasks[0].ClosedAt, current.Tasks[0].ReleaseID = &endedAt, *id
			}
			writeOutsideTaskTestJSON(t, w, current)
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
			id := request.ReleaseID
			if id == "" {
				id = custodyTestRelease
			}
			releaseID.CompareAndSwap(nil, &id)
			writeOutsideTaskTestJSON(t, w, dispatch.TaskRelease{Task: "build", ReleaseID: *releaseID.Load(), ClosedAt: &endedAt,
				Launches: []dispatch.TaskLaunchEnd{{Attempt: attemptID, Number: 1}}})
		case "POST /api/v2/issues/LEGION-210/tasks/build/release/open":
			var request dispatch.TaskReleaseOpen
			id := releaseID.Load()
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil || request.TeamRun != team.TeamRun || id == nil || request.ReleaseID != *id ||
				len(request.Ended) != 1 || request.Ended[0] != (dispatch.TaskLaunchEnd{Attempt: attemptID, Number: 1}) {
				t.Errorf("opened with the wrong stop proof: %+v, %v", request, err)
				w.WriteHeader(http.StatusConflict)
				return
			}
			opened.Add(1)
			writeOutsideTaskTestJSON(t, w, dispatch.TaskRelease{Task: "build", ReleaseID: *id})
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
	boot := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: rig.project,
		outbox:     &outbox{supervisor: rig.sup, project: rig.project, trees: st, log: quietLogger()},
		taskIssues: &taskIssueQueue{client: client}, log: quietLogger()}
	boot.outbox.releaseOutsideForTeam = boot.releaseExecutingTeamTasks
	if err := boot.outbox.suspendIssue(ctx, row, suspension); err != nil || closed.Load() != 0 || opened.Load() != 0 {
		t.Fatalf("a stale lifecycle row started a new close: %v, %d closes and %d opens", err, closed.Load(), opened.Load())
	}
	wrongScope := errors.New("the task's detached scope has not ended")
	scope.prove = func(_ context.Context, loc runtime.Locator, generation uint64) error {
		if loc.Claim != launch.Claim || generation != launch.ProcessGeneration || closed.Load() == 0 {
			t.Fatalf("stop targeted %s/%d before closing exact custody", loc.Claim, generation)
		}
		return wrongScope
	}
	teamStopped.Store(true)
	first := func() error {
		if lifecycle {
			work.taskIssues = &taskIssueQueue{client: client}
			return work.releaseExecutingTeamTasks(ctx, row, true)
		}
		return work.applyTaskSnapshot(ctx, source, client, nil)
	}
	if err := first(); !errors.Is(err, wrongScope) || closed.Load() != 1 || opened.Load() != 0 {
		t.Fatalf("unproved scope returned %v with %d closes and %d opens", err, closed.Load(), opened.Load())
	}
	scope.prove = func(ctx context.Context, loc runtime.Locator, generation uint64) error {
		if loc.Claim != launch.Claim || generation != launch.ProcessGeneration {
			t.Fatalf("retry targeted a different generation: %s/%d", loc.Claim, generation)
		}
		return rig.rt.Suspend(ctx, loc)
	}
	closedSource, err := client.WorkflowSnapshot(ctx, sourceIssue)
	if err != nil {
		t.Fatal(err)
	}
	if err := boot.applyOutsideTasks(ctx, closedSource, client); err != nil || opened.Load() != 0 {
		t.Fatalf("a closed snapshot with exact end proof returned %v with %d opens", err, opened.Load())
	}
	if _, err := st.Pool().Exec(ctx, `update issues set generation = 2 where key = $1`, teamIssue); err != nil {
		t.Fatal(err)
	}
	if err := boot.outbox.suspendIssue(ctx, row, suspension); err != nil {
		t.Fatal(err)
	}
	wantOpens := int32(0)
	if lifecycle {
		wantOpens = 1
	}
	if opened.Load() != wantOpens {
		t.Fatalf("the replayed lifecycle row made %d opens, want %d", opened.Load(), wantOpens)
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

func (r *outsideScopeFixture) SuspendIssue(ctx context.Context, _, _ string, authorize func(context.Context) (bool, error), _ ...func(context.Context, runtime.ActRead) error) error {
	allowed, err := authorize(ctx)
	if allowed {
		return errors.New("the superseded suspension may not stop the pod")
	}
	return err
}
