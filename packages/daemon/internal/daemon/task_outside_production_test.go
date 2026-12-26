package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestProductionOutsideTaskUsesExecutingAdmission(t *testing.T) {
	t.Parallel()
	for _, first := range []string{"source reconcile", "team lifecycle", "operator"} {
		t.Run(first, func(t *testing.T) { checkProductionOutsideTaskRelease(t, first, "build") })
	}
}

func TestOutsideTaskTransferKeepsLaunchAndRelease(t *testing.T) {
	t.Parallel()
	checkProductionOutsideTaskRelease(t, "team lifecycle", "generate-client")
}

func TestFoldedSourceKeepsItsOutsideWorkerUntilTheTeamStops(t *testing.T) {
	t.Parallel()
	checkProductionOutsideTaskRelease(t, "folded source", "build")
}

func checkProductionOutsideTaskRelease(t *testing.T, firstActor, slotID string) {
	t.Helper()
	const teamIssue = "LEGION-209"
	const sourceIssue = "LEGION-210"
	const attemptID = "5a78e32f-ff9c-40b2-a9df-3ab4b0dc6dda"
	const otherIssue = "LEGION-211"
	const otherRun = "747d3ac3-cdf4-45b2-900b-6d8eb572b011"
	const otherAttempt = "ed4a66b4-e1da-4e2e-8283-39286058693f"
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
		"repository":"example/project","plan":{"tasks":[{"id":%[3]q,"role":"generator","type":"implementation","role_prompt":"Build the generated client."}]},
		"tasks":[{"id":%[3]q,"key":"build","role":"generator","attempt":%[2]q,"team_run":%[1]q,"readiness_revision":7,"launch_ready":true}],
		"attempts":[{"id":%[2]q,"task":"build","task_key":"build","team_project":"LEGION","team_issue":"LEGION-209","team_run":%[1]q,"current":true,"definition":{"id":"build","role":"generator","type":"implementation","role_prompt":"Build the generated client."}}]}`, team.TeamRun, attemptID, slotID)
	var source dispatch.WorkflowSnapshot
	if err := json.Unmarshal([]byte(sourceJSON), &source); err != nil {
		t.Fatal(err)
	}
	var confirmed, closed, opened atomic.Int32
	var teamStopped, sourceFolded atomic.Bool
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
	apps := roleApps(func(_ context.Context, issue string, name claim.Role) (record.PlanRole, bool, error) {
		if issue == teamIssue && name == "generator" {
			return record.PlanRole{Role: string(name), Type: stepplan.TypeTesting}, true, nil
		}
		return record.PlanRole{}, false, nil
	})
	scope := &outsideScopeFixture{Runtime: rig.rt, onSpawn: func(ctx context.Context, spec runtime.SpawnSpec) {
		if app, err := apps.Of(ctx, spec.Issue, spec.Role); err != nil || app != appauth.Implement {
			t.Errorf("outside implementation worker received App %q, error %v", app, err)
		}
		if app, err := apps.Of(t.Context(), spec.Issue, spec.Role); err != nil || app != appauth.Review {
			t.Errorf("the team's own testing worker received App %q, error %v", app, err)
		}
		if _, err := apps.Of(ctx, "LEGION-211", spec.Role); !errors.Is(err, appauth.ErrRoleNotDefined) {
			t.Errorf("an unrelated worker received outside-role authority: %v", err)
		}
	}}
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
			if sourceFolded.Load() {
				current.Open, current.Status = false, record.DoneStatus
				current.Tasks[0].LaunchReady, current.Tasks[0].ReleaseRequired = false, true
			}
			if opened.Load() != 0 {
				current.Tasks[0].Attempt, current.Tasks[0].TeamRun = "", ""
				current.Tasks[0].Ready, current.Tasks[0].LaunchReady = true, false
				current.Attempts = nil
			} else if id := releaseID.Load(); id != nil {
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
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil || request.TeamRun != team.TeamRun ||
				request.Attempt != attemptID || !teamStopped.Load() && !sourceFolded.Load() {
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
			if sourceFolded.Load() {
				opened.Add(1)
				t.Error("the daemon tried to open the folded source's grant")
				w.WriteHeader(http.StatusConflict)
				return
			}
			var request dispatch.TaskReleaseOpen
			id := releaseID.Load()
			launch, found, readErr := st.LatestTaskLaunch(r.Context(), sourceIssue, "build", attemptID)
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil || request.TeamRun != team.TeamRun || id == nil || request.ReleaseID != *id ||
				readErr != nil || !found || launch.EndedAt == nil ||
				len(request.Ended) != 1 || request.Ended[0] != (dispatch.TaskLaunchEnd{Attempt: attemptID, Number: 1, BindingID: launch.BindingID}) {
				t.Errorf("opened with the wrong stop proof: %+v, %v", request, err)
				w.WriteHeader(http.StatusConflict)
				return
			}
			opened.Add(1)
			writeOutsideTaskTestJSON(t, w, dispatch.TaskRelease{Task: "build", ReleaseID: *id})
		case "POST /api/v2/issues/LEGION-210/tasks/build/take":
			var request dispatch.TaskTake
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil ||
				request.TeamIssue != otherIssue || request.TeamRun != otherRun || request.ReadinessRevision != 7 {
				t.Errorf("the second team's take = %+v, %v", request, err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if opened.Load() == 0 {
				http.Error(w, "the task remains closed", http.StatusConflict)
				return
			}
			writeOutsideTaskTestJSON(t, w, dispatch.TaskGrant{Task: "build", TeamRun: otherRun, Attempt: otherAttempt})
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
	if err != nil || !found || launch.TaskLaunch != (claim.TaskLaunch{Issue: sourceIssue, Task: "build", Attempt: attemptID, Launch: 1}) ||
		launch.ProcessGeneration == 0 || launch.ProcessLocator == nil {
		t.Fatalf("original launch = %+v, %t, %v", launch, found, err)
	}
	if closed.Load() != 0 || opened.Load() != 0 || len(rig.rt.CallsOf("Stop")) != 0 {
		t.Fatal("source backlog released the executing team's process")
	}
	boot := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: rig.project,
		outbox:     &outbox{supervisor: rig.sup, project: rig.project, trees: st, log: quietLogger()},
		taskIssues: &taskIssueQueue{client: client}, log: quietLogger()}
	boot.outbox.releaseOutsideForTeam = boot.releaseExecutingTeamTasks
	if err := boot.outbox.suspendIssue(ctx, row, suspension); err != nil || closed.Load() != 0 || opened.Load() != 0 {
		t.Fatalf("a stale lifecycle row started a new close: %v, %d closes and %d opens", err, closed.Load(), opened.Load())
	}
	if firstActor == "folded source" {
		sourceFolded.Store(true)
		folded, err := client.WorkflowSnapshot(ctx, sourceIssue)
		if err != nil || folded.Open || folded.Status != record.DoneStatus || len(folded.Tasks) != 1 {
			t.Fatalf("read folded source: %+v, %v", folded, err)
		}
		slot := folded.Tasks[0]
		if slot.Key != "build" || slot.TeamRun != team.TeamRun || slot.Attempt != attemptID ||
			!slot.ReleaseRequired || slot.ClosedAt != nil || slot.Cancelled || slot.LaunchReady || launch.EndedAt != nil {
			t.Fatalf("the fold must name the original open grant and its running launch: slot %+v, launch %+v", slot, launch)
		}
		scope.prove = func(ctx context.Context, loc runtime.Locator, _ uint64) error {
			return rig.rt.Stop(ctx, loc)
		}
		// A release flag from the source cannot end work controlled by another team.
		for _, reconciler := range []*workflowRuntime{work, boot} {
			if err := reconciler.applyOutsideTasks(ctx, folded, client); err != nil || closed.Load() != 0 || opened.Load() != 0 ||
				len(rig.rt.CallsOf("Stop")) != 0 || len(rig.rt.CallsOf("Spawn")) != 1 {
				t.Fatalf("the folded source changed outside execution: %v, %d closes, %d opens, %d stops, and %d starts",
					err, closed.Load(), opened.Load(), len(rig.rt.CallsOf("Stop")), len(rig.rt.CallsOf("Spawn")))
			}
		}
		retained, err := st.ReadTaskLaunch(ctx, launch.TaskLaunch, launch.TeamRun)
		if err != nil || !reflect.DeepEqual(retained, launch) {
			t.Fatalf("source fold changed the executing team's binding: before %+v, after %+v, error %v", launch, retained, err)
		}
		observed, err := rig.rt.Probe(ctx, *launch.ProcessLocator)
		if err != nil || observed.Kind != runtime.Alive {
			t.Fatalf("the outside process is %s after the source fold: %v", observed.Kind, err)
		}

		teamStopped.Store(true)
		scopeCalls := 0
		scope.prove = func(ctx context.Context, loc runtime.Locator, generation uint64) error {
			scopeCalls++
			if closed.Load() != 1 || generation != launch.ProcessGeneration || !reflect.DeepEqual(loc, *launch.ProcessLocator) {
				t.Fatalf("scope end got locator %+v generation %d and %d closes, want %+v generation %d after one close",
					loc, generation, closed.Load(), launch.ProcessLocator, launch.ProcessGeneration)
			}
			return rig.rt.Stop(ctx, loc)
		}
		if err := work.applyTaskSnapshot(ctx, folded, client, nil); err != nil || closed.Load() != 1 || scopeCalls != 1 || opened.Load() != 0 {
			t.Fatalf("executing team's stop = %v with %d closes, %d scope ends and %d opens, want one close, one scope end and no opens",
				err, closed.Load(), scopeCalls, opened.Load())
		}
		ended, err := st.ReadTaskLaunch(ctx, launch.TaskLaunch, launch.TeamRun)
		if err != nil || ended.EndedAt == nil {
			t.Fatalf("no durable end for the old launch: %+v, %v", ended, err)
		}
		original := ended
		original.EndedAt = nil
		if !reflect.DeepEqual(launch, original) {
			t.Fatalf("team stop changed the original binding: before %+v, after %+v", launch, ended)
		}
		observed, err = rig.rt.Probe(ctx, *launch.ProcessLocator)
		if err != nil || observed.Kind != runtime.Gone {
			t.Fatalf("old process scope is %s after the team stopped: %v", observed.Kind, err)
		}
		closedSource, err := client.WorkflowSnapshot(ctx, sourceIssue)
		if err != nil || len(closedSource.Tasks) != 1 || closedSource.Tasks[0].ClosedAt == nil ||
			closedSource.Tasks[0].Attempt != attemptID || closedSource.Tasks[0].TeamRun != team.TeamRun {
			t.Fatalf("the original grant did not remain closed: %+v, %v", closedSource, err)
		}
		if err := work.applyTaskSnapshot(ctx, closedSource, client, nil); err != nil || closed.Load() != 1 || scopeCalls != 1 || opened.Load() != 0 {
			t.Fatalf("replay of the team's stop = %v with %d closes, %d scope ends and %d opens, want one close, one scope end and no opens",
				err, closed.Load(), scopeCalls, opened.Load())
		}
		replayed, err := st.ReadTaskLaunch(ctx, launch.TaskLaunch, launch.TeamRun)
		if err != nil || !reflect.DeepEqual(replayed, ended) {
			t.Fatalf("replay changed the old launch: before %+v, after %+v, error %v", ended, replayed, err)
		}
		executing, err := client.WorkflowSnapshot(ctx, teamIssue)
		local, localErr := store.ReadTaskTeam(ctx, st.Pool(), "LEGION", teamIssue, team.TeamRun)
		if err != nil || !executing.Open || executing.Status != "backlog" || !holdsOwnPlan(executing, "LEGION", team.TeamRun) ||
			localErr != nil || !local.Admitted || local.StoppedBy != "" || local.Status != "in_progress" {
			t.Fatalf("the team stop no longer identifies the original execution: Dispatch %+v, %v; local %+v, %v", executing, err, local, localErr)
		}
		return
	}
	wrongScope := errors.New("the task's detached scope has not ended")
	scope.prove = func(_ context.Context, loc runtime.Locator, generation uint64) error {
		if loc.Claim != launch.Claim || generation != launch.ProcessGeneration || loc.Incarnation != launch.ProcessLocator.Incarnation || closed.Load() == 0 {
			t.Fatalf("stop targeted %s/%d at %q before closing exact custody", loc.Claim, generation, loc.Incarnation)
		}
		return wrongScope
	}
	teamStopped.Store(true)
	first := func() error {
		switch firstActor {
		case "team lifecycle":
			work.taskIssues = &taskIssueQueue{client: client}
			return work.releaseExecutingTeamTasks(ctx, row, true)
		case "operator":
			if _, err := client.CloseTaskRelease(ctx, sourceIssue, "build", dispatch.TaskReleaseClose{
				TeamRun: team.TeamRun, Attempt: attemptID,
			}); err != nil {
				return err
			}
			closedSource, err := client.WorkflowSnapshot(ctx, sourceIssue)
			if err != nil {
				return err
			}
			return work.applyTaskSnapshot(ctx, closedSource, client, nil)
		default:
			return work.applyTaskSnapshot(ctx, source, client, nil)
		}
	}
	if err := first(); !errors.Is(err, wrongScope) || closed.Load() != 1 || opened.Load() != 0 {
		t.Fatalf("unproved scope returned %v with %d closes and %d opens", err, closed.Load(), opened.Load())
	}
	scope.prove = func(ctx context.Context, loc runtime.Locator, generation uint64) error {
		if loc.Claim != launch.Claim || generation != launch.ProcessGeneration || loc.Incarnation != launch.ProcessLocator.Incarnation {
			t.Fatalf("retry targeted a different process: %s/%d at %q", loc.Claim, generation, loc.Incarnation)
		}
		return rig.rt.Stop(ctx, loc)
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
	wantOpens := int32(1)
	if firstActor == "operator" {
		wantOpens = 0
	}
	if opened.Load() != wantOpens {
		t.Fatalf("the replayed lifecycle row made %d opens, want %d", opened.Load(), wantOpens)
	}
	if err := boot.outbox.suspendIssue(ctx, row, suspension); err != nil || opened.Load() != wantOpens {
		t.Fatalf("retry changed standing custody: %v, %d opens, want %d", err, opened.Load(), wantOpens)
	}
	grant, err := client.TakeTask(ctx, sourceIssue, "build", dispatch.TaskTake{
		TeamIssue: otherIssue, TeamRun: otherRun, RequestID: "16a251a2-2c29-4adb-950a-4a789130307c", ReadinessRevision: 7,
	})
	if firstActor == "operator" {
		if !taskCustodyRefusal(err) || releaseID.Load() == nil || *releaseID.Load() != custodyTestRelease {
			t.Fatalf("the operator's close did not stand: grant %+v, %v", grant, err)
		}
	} else if err != nil || grant.Attempt != otherAttempt || grant.TeamRun != otherRun {
		t.Fatalf("another team could not take the released task: %+v, %v", grant, err)
	}
	var sourceAdmitted bool
	if err := st.Pool().QueryRow(ctx, `select exists (select 1 from slots where issue = $1)`, sourceIssue).Scan(&sourceAdmitted); err != nil || sourceAdmitted {
		t.Fatalf("source admission = %v, %v", sourceAdmitted, err)
	}
}

type outsideScopeFixture struct {
	runtime.Runtime
	prove   func(context.Context, runtime.Locator, uint64) error
	onSpawn func(context.Context, runtime.SpawnSpec)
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

func (r *outsideScopeFixture) Spawn(ctx context.Context, spec runtime.SpawnSpec) (runtime.Locator, error) {
	if r.onSpawn != nil {
		r.onSpawn(ctx, spec)
	}
	return r.Runtime.Spawn(ctx, spec)
}

func TestOutsideLaunchesCannotBothBindTheSameRoleGeneration(t *testing.T) {
	t.Parallel()
	const teamIssue = "LEGION-209"
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	if _, err := st.Pool().Exec(ctx, `insert into slots (issue, index, admitted_at) values ($1, 0, now())`, teamIssue); err != nil {
		t.Fatal(err)
	}
	team, err := st.ReserveTaskTake(ctx, teamIssue, "@plan", 1)
	if err != nil {
		t.Fatal(err)
	}
	worker, err := claim.NewToken("legion", teamIssue, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.AdmitTaskClaim(ctx, supervise.Claim{Token: worker, Issue: teamIssue, Project: "legion",
		Tree: teamIssue, Role: claim.RoleImplementer, State: supervise.StateLaunching, Generation: 1}); err != nil {
		t.Fatal(err)
	}
	loc := runtime.Locator{Runtime: runtime.RuntimeSandbox, Claim: worker, Incarnation: runtime.SandboxIncarnation("team-pod", 1),
		Sandbox: &runtime.SandboxLocator{Namespace: "test", Name: "team", PodUID: "team-pod",
			Container: runtime.IssuePodContainer, Generation: 1, TaskRepository: "example/project"}}
	launches := make([]store.SavedTaskLaunch, 0, 2)
	for _, attempt := range []claim.TaskLaunch{
		{Issue: "LEGION-210", Task: "build", Attempt: "5a78e32f-ff9c-40b2-a9df-3ab4b0dc6dda", Launch: 1},
		{Issue: "LEGION-211", Task: "build", Attempt: "24ba7cc0-9418-4c22-9ce0-52148a4bd885", Launch: 1},
	} {
		launch, err := st.ReserveTaskLaunch(ctx, attempt, team.TeamRun, worker)
		if err != nil {
			t.Fatal(err)
		}
		launches = append(launches, launch)
	}
	answers := make(chan error, len(launches))
	for _, launch := range launches {
		go func() { answers <- st.BindTaskProcessAt(ctx, launch, loc) }()
	}
	bound, refused := 0, 0
	for range launches {
		switch err := <-answers; {
		case err == nil:
			bound++
		case errors.Is(err, store.ErrTaskCustodyChanged):
			refused++
		default:
			t.Fatal(err)
		}
	}
	if bound != 1 || refused != 1 {
		t.Fatalf("physical role generation binds = %d, refusals = %d", bound, refused)
	}
	for _, launch := range launches {
		got, err := st.ReadTaskLaunch(ctx, launch.TaskLaunch, team.TeamRun)
		if err != nil {
			t.Fatal(err)
		}
		if got.ProcessGeneration == 0 {
			if err := st.EndUnstartedTaskLaunch(ctx, got); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if got.ProcessLocator == nil || got.ProcessLocator.Incarnation != loc.Incarnation ||
			got.ProcessLocator.Claim != worker || got.EndedAt != nil {
			t.Fatalf("bound physical slot lost its exact authority: %+v", got)
		}
	}
}

func TestOutsideRosterGrantRetainsItsExactReleaseStateAcrossRestart(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st, take := newOutsideBeforeReservation(t)
	if _, err := st.Pool().Exec(ctx, `update issues set stopped_by = key where key = $1`, custodyTestIssue); err != nil {
		t.Fatal(err)
	}
	const laterAttempt = "528c56f6-5aa4-4a2d-84b3-d05e2a389a23"
	const laterRelease = "c17f51c8-ecde-4280-8646-b0c544c36929"
	prior := store.OutsideTaskGrant{Issue: take.Issue, Task: take.Task, Attempt: custodyTestAttempt,
		TeamRun: take.TeamRun, Team: custodyTestIssue}
	later := prior
	later.Attempt = laterAttempt

	var reads atomic.Int32
	var laterOnRoster atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v2/projects/LEGION/outside-task-grants":
			standing := dispatch.OutsideTaskGrant{Issue: prior.Issue, Task: prior.Task, Attempt: prior.Attempt,
				TeamRun: prior.TeamRun, TeamIssue: prior.Team, Revision: 7}
			if laterOnRoster.Load() {
				standing.Attempt, standing.Revision = later.Attempt, 8
			}
			writeOutsideTaskTestJSON(t, w, struct {
				Grants []dispatch.OutsideTaskGrant `json:"grants"`
			}{Grants: []dispatch.OutsideTaskGrant{standing}})
		case "GET /api/v2/issues/" + take.Issue + "/workflow":
			reads.Add(1)
			http.Error(w, "source issue is private", http.StatusNotFound)
		default:
			t.Errorf("unexpected Dispatch request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	newQueue := func(local *store.Store) *taskIssueQueue {
		t.Helper()
		client := dispatch.New(server.URL, 1, server.Client().Transport)
		work := &workflowRuntime{pool: local.Pool(), bootStore: local, dispatch: client, dispatchProject: "LEGION", log: quietLogger()}
		queue, err := newTaskIssueQueue(work, client, nil)
		if err != nil {
			t.Fatal(err)
		}
		return queue
	}
	readRoster := func(queue *taskIssueQueue, wantAttempt string) {
		t.Helper()
		if grants, err := queue.outsideGrants(ctx); err != nil || len(grants) != 1 || grants[0].Attempt != wantAttempt {
			t.Fatalf("read exact roster observation %s: %+v, %v", wantAttempt, grants, err)
		}
	}

	queue := newQueue(st)
	readRoster(queue, prior.Attempt)
	if err := st.RecordOutsideTaskRelease(ctx, prior, custodyTestRelease); err != nil {
		t.Fatal(err)
	}
	laterOnRoster.Store(true)
	readRoster(queue, later.Attempt)
	restarted := newQueue(openOutboxStore(t, st.Pool()))
	team := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION"}
	if _, err := restarted.requireStopRelease(ctx, team, "restart-resume"); !dispatch.Missing(err) || reads.Load() != 1 {
		t.Fatalf("the roster-only retake must fence resume after restart: %v, source reads %d", err, reads.Load())
	}
	if err := restarted.work.bootStore.RecordOutsideTaskRelease(ctx, later, laterRelease); err != nil {
		t.Fatal(err)
	}
	readRoster(restarted, later.Attempt)
	restarted = newQueue(openOutboxStore(t, st.Pool()))
	if sources, err := restarted.requireStopRelease(ctx, team, "restart-resume"); err != nil || len(sources) != 0 || reads.Load() != 1 {
		t.Fatalf("a stale roster entry for an acknowledged grant fenced resume after restart: %v, sources %v, source reads %d",
			err, sources, reads.Load())
	}
}
