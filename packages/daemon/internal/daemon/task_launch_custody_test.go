package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

const custodyTestIssue = "LEGION-209"
const custodyTestAttempt = "a73401a7-e801-46bd-b838-598b80b0cae1"

func taskCustodyTestStore(t *testing.T) *store.Store {
	t.Helper()
	st := openOutboxStore(t, isolatedOutboxPool(t))
	if _, err := st.Pool().Exec(t.Context(), `insert into issues (key, project, tree, title, phase, generation, status, rank, last_dispatch_seq)
		values ($1, 'LEGION', $1, 'Build the fixture', 'implementing', 1, 'in_progress', 'A', 1)`, custodyTestIssue); err != nil {
		t.Fatal(err)
	}
	return st
}

func TestFoldCleanupWaitsForALiveTaskAndAccountsForTheGoneLocator(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	r := newIssueRig(t)
	r.sup.store, r.sup.deps.Store = st, st
	lifecycle, err := st.OpenTreeLifecycle(ctx, r.project, custodyTestIssue, treelifecycle.AuthorityWorkflow)
	if err != nil {
		t.Fatal(err)
	}
	worker, machine, _ := readyExecutionWorker(t, r, lifecycle.Epoch, "fold-outbox-worker")
	take, err := st.ReserveTaskTake(ctx, custodyTestIssue, "build", 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
		t.Fatal(err)
	}
	id := claim.TaskLaunch{Issue: custodyTestIssue, Task: take.Task, Attempt: custodyTestAttempt, Launch: 1}
	launch, err := st.ReserveTaskLaunch(ctx, id, take.TeamRun, worker)
	if err != nil {
		t.Fatal(err)
	}
	held := machine.View().Claim
	if held.Locator == nil {
		t.Fatalf("the registered worker %s has no locator", worker)
	}
	if err := st.BindTaskProcess(ctx, launch, held.Generation); err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskSession(ctx, launch, held.Session); err != nil {
		t.Fatal(err)
	}

	var woken []string
	runner := &outbox{supervisor: r.sup, wakeFoldTasks: func(issue string) { woken = append(woken, issue) }}
	if err := runner.waitForFoldTaskRelease(ctx, custodyTestIssue); !errors.Is(err, wait.ErrWaiting) {
		t.Fatalf("fold cleanup with a live process answered %v, want a wait", err)
	}
	if !reflect.DeepEqual(woken, []string{custodyTestIssue}) || len(r.rt.CallsOf("Stop")) != 0 {
		t.Fatalf("live custody woke %v and made %d stops, want reconciliation of the owning issue and no stop", woken, len(r.rt.CallsOf("Stop")))
	}

	if err := r.rt.Stop(ctx, *held.Locator); err != nil {
		t.Fatal(err)
	}
	stillOwed, err := st.ReadTaskLaunch(ctx, id, take.TeamRun)
	if err != nil || stillOwed.EndedAt != nil {
		t.Fatalf("the gone process's local launch is %+v, error %v, want no end yet", stillOwed, err)
	}
	if err := runner.waitForFoldTaskRelease(ctx, custodyTestIssue); err != nil {
		t.Fatalf("fold cleanup with an observed gone process answered %v, want the old custody settled", err)
	}
	ended, err := st.ReadTaskLaunch(ctx, id, take.TeamRun)
	if err != nil || ended.EndedAt == nil || ended.TaskLaunchProof != stillOwed.TaskLaunchProof ||
		!reflect.DeepEqual(ended.ProcessLocator, held.Locator) || len(woken) != 1 || len(r.rt.CallsOf("Stop")) != 1 {
		t.Fatalf("fold cleanup changed the binding or tried to stop the absent process: launch %+v, error %v, wakes %v, stops %d",
			ended, err, woken, len(r.rt.CallsOf("Stop")))
	}
	assertExecutionCount(t, st, 1)
}

type lostTakeResponse struct {
	http.RoundTripper
	lost bool
}

func (tr *lostTakeResponse) RoundTrip(req *http.Request) (*http.Response, error) {
	res, err := tr.RoundTripper.RoundTrip(req)
	if err != nil || tr.lost || res.StatusCode != http.StatusOK {
		return res, err
	}
	tr.lost = true
	res.Body.Close()
	return nil, io.ErrUnexpectedEOF
}

func TestTaskLaunchRecoversCommittedTakeWhenTheReplyIsLost(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	var mu sync.Mutex
	var takes []dispatch.TaskTake
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/v2/issues/LEGION-209/tasks/build/take" {
			http.NotFound(w, r)
			return
		}
		var take dispatch.TaskTake
		if err := json.NewDecoder(r.Body).Decode(&take); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		takes = append(takes, take)
		if !reflect.DeepEqual(take, takes[0]) || take.ReadinessRevision != 7 || take.RequestID == "" || take.DependencyInputs != nil {
			w.WriteHeader(http.StatusConflict)
			return
		}
		_ = json.NewEncoder(w).Encode(dispatch.TaskGrant{Task: "build", TeamRun: take.TeamRun, Attempt: custodyTestAttempt})
	}))
	t.Cleanup(s.Close)
	client := dispatch.New(s.URL, 1, &lostTakeResponse{RoundTripper: s.Client().Transport})
	w := &workflowRuntime{bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: "legion"}
	snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true}
	ready := dispatch.WorkflowTaskSlot{Key: "build", Ready: true, ReadinessRevision: 7}
	if err := w.launchSelectedTask(ctx, snapshot, ready); err == nil {
		t.Fatal("the committed take's response was delivered")
	}
	pending, err := st.ReserveTaskTake(ctx, custodyTestIssue, "build", 7)
	if err != nil || pending.Attempt != "" {
		t.Fatalf("durable take after the reply loss = %+v, %v", pending, err)
	}
	restarted := &workflowRuntime{bootStore: st, dispatch: dispatch.New(s.URL, 1, s.Client().Transport), dispatchProject: "LEGION", projectID: "legion"}
	held := dispatch.WorkflowTaskSlot{Key: "build", TeamRun: pending.TeamRun, Attempt: custodyTestAttempt, ReadinessRevision: 8, LaunchReady: true}
	if err := restarted.launchSelectedTask(ctx, snapshot, held); err != nil {
		t.Fatal(err)
	}
	saved, err := st.ReserveTaskTake(ctx, custodyTestIssue, "build", 7)
	if err != nil || saved.Attempt != custodyTestAttempt || saved.RequestID != pending.RequestID {
		t.Fatalf("replayed committed take = %+v, %v, want the original attempt and request", saved, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(takes) != 2 || !reflect.DeepEqual(takes[0], takes[1]) {
		t.Fatalf("Dispatch received takes %+v, want the same saved take twice", takes)
	}
}

func TestTaskLaunchDoesNotSpawnUntilDispatchConfirms(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	r := newIssueRig(t)
	r.sup.store, r.sup.deps.Store = st, st
	take, err := st.ReserveTaskTake(ctx, custodyTestIssue, "build", 5)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
		t.Fatal(err)
	}
	client := &taskConfirmationTestClient{team: take.TeamRun}
	w := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: "legion", outbox: &outbox{supervisor: r.sup}}
	snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true,
		Attempts: []dispatch.WorkflowAttempt{{ID: custodyTestAttempt, TaskKey: "build", TeamRun: take.TeamRun,
			Definition: dispatch.WorkflowTask{ID: "build", Role: "implementer"}}}}
	slot := dispatch.WorkflowTaskSlot{Key: "build", TeamRun: take.TeamRun, Attempt: custodyTestAttempt, LaunchReady: true, ReadinessRevision: 6}
	if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil {
		t.Fatal(err)
	}
	if launches := r.rt.CallsOf("Spawn"); len(launches) != 0 {
		t.Fatalf("the refused confirmation started %d processes", len(launches))
	}
	saved, found, err := st.LatestTaskLaunch(ctx, custodyTestIssue, "build", custodyTestAttempt)
	if err != nil || !found || saved.BindingID == "" || client.confirmations != 0 || saved.ProcessGeneration != 0 {
		t.Fatalf("custody after refused confirmation = %+v, %t, %v, want the original reservation without a process or confirmation", saved, found, err)
	}
	client.acceptedRevision = 7
	slot.ReadinessRevision = 7
	confirmed, err := client.ConfirmTaskLaunch(ctx, saved.Issue, saved.Attempt, saved.Launch,
		report.Binding{TeamRun: saved.TeamRun, BindingID: saved.BindingID, ReadinessRevision: slot.ReadinessRevision,
			Repository: "acme/widgets", Revision: "afc27ea4919b09d87d4eded8c9fd40ff2636f666"})
	if err != nil {
		t.Fatal(err)
	}
	snapshot.Attempts[0].Launches = []dispatch.WorkflowLaunch{{
		Number: saved.Launch, Placement: confirmed.Placement, ReportWriteRoute: confirmed.ReportWriteRoute,
	}}
	restarted := newIssueRig(t)
	restarted.sup.store, restarted.sup.deps.Store = st, st
	restarted.sup.deps.Specs = custodyPlacementSpecs{}
	w.outbox.supervisor = restarted.sup
	if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil {
		t.Fatal(err)
	}
	if launches := restarted.rt.CallsOf("Spawn"); len(launches) != 1 || launches[0].Spec.ReviewHead != "afc27ea4919b09d87d4eded8c9fd40ff2636f666" {
		t.Fatalf("after the daemon restarted, launches = %+v, want one using Dispatch's exact recorded revision", launches)
	}
	admitted, found, err := st.LatestTaskLaunch(ctx, custodyTestIssue, "build", custodyTestAttempt)
	if err != nil || !found || admitted.BindingID != saved.BindingID || admitted.ProcessGeneration == 0 {
		t.Fatalf("custody after confirmed launch = %+v, %t, %v, want the same binding with a real process", admitted, found, err)
	}

	before := client.confirmations
	for range 4 {
		if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil {
			t.Fatal(err)
		}
	}
	if client.confirmations != before {
		t.Fatalf("reconciling a confirmed launch without a ready session sent %d more confirmation PUTs, want none", client.confirmations-before)
	}

	snapshot.Attempts[0].Launches[0].ReportWriteRoute = ""
	if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil {
		t.Fatal(err)
	}
	if client.confirmations != before+1 {
		t.Fatalf("reconciling an earlier launch without a report route sent %d confirmation PUTs, want one", client.confirmations-before)
	}
	if launches := restarted.rt.CallsOf("Spawn"); len(launches) != 1 {
		t.Fatalf("reconciling a held launch started more processes: %+v", launches)
	}
}

func TestRepairsAndRetryLeaveACancelledSameRoleTaskAlone(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		wantTakes int
	}{
		{name: "held attempt"},
		{name: "pending take refused", wantTakes: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const cancelled, live = "review-cancelled", "review-live"
			const cancelledAttempt = "8028c277-70f7-4c66-9414-be1725601933"
			const role = claim.RoleReviewer
			ctx := t.Context()
			st := taskCustodyTestStore(t)
			if _, err := st.Pool().Exec(ctx, `insert into slots (issue, index, admitted_at) values ($1, 0, now())`, custodyTestIssue); err != nil {
				t.Fatal(err)
			}
			r := newIssueRig(t)
			if _, err := st.OpenTreeLifecycle(ctx, r.project, custodyTestIssue, treelifecycle.AuthorityWorkflow); err != nil {
				t.Fatal(err)
			}
			obsolete, err := st.ReserveTaskTake(ctx, custodyTestIssue, cancelled, 5)
			if err != nil {
				t.Fatal(err)
			}
			take, err := st.ReserveTaskTake(ctx, custodyTestIssue, live, 5)
			if err != nil {
				t.Fatal(err)
			}
			if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
				t.Fatal(err)
			}
			worker, err := claim.AgentToken(r.project, custodyTestIssue, live)
			if err != nil {
				t.Fatal(err)
			}
			reserved, err := st.ReserveTaskLaunch(ctx, claim.TaskLaunch{
				Issue: custodyTestIssue, Task: live, Attempt: custodyTestAttempt, Launch: 1,
			}, take.TeamRun, worker)
			if err != nil {
				t.Fatal(err)
			}

			definition := dispatch.WorkflowTask{ID: live, Role: string(role), Agent: live}
			snapshot := dispatch.WorkflowSnapshot{
				Issue: custodyTestIssue, Project: "LEGION", Status: "in_progress", Open: true, Labeled: true, Revision: 6,
				Admission: dispatch.WorkflowAdmission{Eligible: true},
				Plan:      &dispatch.WorkflowPlan{ID: "selected-plan", Tasks: []dispatch.WorkflowTask{definition}},
				Tasks: []dispatch.WorkflowTaskSlot{
					{ID: cancelled, Key: cancelled, Role: string(role), Cancelled: true, CancelReason: new("remove the duplicate review"), ReadinessRevision: 6},
					{ID: live, Key: live, Role: string(role), Attempt: custodyTestAttempt, TeamRun: take.TeamRun, LaunchReady: true, ReadinessRevision: 6},
				},
				Attempts: []dispatch.WorkflowAttempt{
					{ID: custodyTestAttempt, TaskKey: live, TeamRun: take.TeamRun, Definition: definition, Current: true},
				},
			}
			stale := snapshot.Tasks[0]
			if tc.wantTakes == 0 {
				if err := st.RecordTaskTake(ctx, obsolete, cancelledAttempt); err != nil {
					t.Fatal(err)
				}
				stale.Attempt, stale.TeamRun, stale.LaunchReady = cancelledAttempt, obsolete.TeamRun, true
				snapshot.Attempts = append(snapshot.Attempts, dispatch.WorkflowAttempt{
					ID: cancelledAttempt, TaskKey: cancelled, TeamRun: obsolete.TeamRun,
					Definition: dispatch.WorkflowTask{ID: cancelled, Role: string(role), Agent: cancelled},
				})
			}
			var takes int
			client := &cancelledSlotTestClient{
				taskConfirmationTestClient: taskConfirmationTestClient{team: take.TeamRun, acceptedRevision: 6},
				take: func(issue, task string, input dispatch.TaskTake) (dispatch.TaskGrant, error) {
					takes++
					want := dispatch.TaskTake{TeamRun: obsolete.TeamRun, RequestID: obsolete.RequestID, ReadinessRevision: 5}
					if issue != custodyTestIssue || task != cancelled || !reflect.DeepEqual(input, want) {
						t.Errorf("take for %s/%s = %+v, want the saved %s/%s take %+v", issue, task, input, custodyTestIssue, cancelled, want)
					}
					return dispatch.TaskGrant{}, &dispatch.Error{Status: http.StatusConflict}
				},
			}
			workflow := func(sup *supervisor) *workflowRuntime {
				sup.store, sup.deps.Store, sup.deps.Runtime = st, st, r.rt
				sup.deps.TaskClaim, sup.deps.TaskProcessHeld = st.HasTaskClaim, st.TaskProcessHeld
				return &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: r.project,
					outbox: &outbox{supervisor: sup}, log: quietLogger()}
			}
			w := workflow(r.sup)
			reconcile := func(stage string) store.SavedTaskLaunch {
				t.Helper()
				if err := w.launchSelectedTask(ctx, snapshot, stale); err != nil {
					t.Fatalf("%s: reconsider the cancelled slot: %v", stage, err)
				}
				if launches, err := st.TaskLaunches(ctx, custodyTestIssue, cancelled); err != nil || len(launches) != 0 {
					t.Fatalf("%s: cancelled slot's launches = %+v, error %v, want none", stage, launches, err)
				}
				if err := w.applyTaskSnapshot(ctx, snapshot, nil, nil); err != nil {
					t.Fatalf("%s: apply the task snapshot: %v", stage, err)
				}
				spawns, resumes := r.rt.CallsOf("Spawn"), r.rt.CallsOf("Resume")
				launch, found, err := st.LatestTaskLaunch(ctx, custodyTestIssue, live, custodyTestAttempt)
				if err != nil || !found || launch.TaskLaunch != reserved.TaskLaunch || launch.BindingID != reserved.BindingID ||
					launch.ProcessGeneration == 0 || launch.ProcessLocator == nil || launch.EndedAt != nil ||
					len(spawns) != 1 || spawns[0].Spec.Claim != worker || spawns[0].Spec.Role != role || len(resumes) != 0 {
					t.Fatalf("%s: live launch %+v, found %t, error %v, spawns %+v, resumes %+v, want one start of the sibling under binding %s",
						stage, launch, found, err, spawns, resumes, reserved.BindingID)
				}
				return launch
			}
			started := reconcile("repair the saved launch")
			if tc.wantTakes != 0 {
				if _, err := st.ReserveTaskTake(ctx, custodyTestIssue, cancelled, 5); !errors.Is(err, store.ErrTaskCustodyChanged) {
					t.Fatalf("the cancelled take's original request lacks a durable refusal: %v", err)
				}
			}
			snapshot.Attempts[0].Launches = []dispatch.WorkflowLaunch{{Number: started.Launch, ReportWriteRoute: report.DurableWriteRoute,
				Placement: &report.Placement{Workspace: "issue", PlaceKey: custodyTestIssue}}}
			slices.Reverse(snapshot.Tasks)
			reconcile("duplicate readiness notice")

			saved, found, err := st.ReadClaim(ctx, worker)
			if err != nil || !found || saved.Locator == nil || saved.Generation != started.ProcessGeneration {
				t.Fatalf("read the sibling's claim for restart: %+v, found %t, error %v", saved, found, err)
			}
			r.sup.stop()
			restarted := newIssueRig(t)
			w = workflow(restarted.sup)
			if _, err := restarted.sup.restore(ctx, []supervise.Claim{saved}); err != nil {
				t.Fatalf("restore the sibling's claim from its stored process: %v", err)
			}
			after := reconcile("roster after restart")
			if after.ProcessGeneration != started.ProcessGeneration || !reflect.DeepEqual(after.ProcessLocator, started.ProcessLocator) {
				t.Fatalf("restart moved the sibling's process from %+v to %+v", started, after)
			}
			if takes != tc.wantTakes {
				t.Fatalf("Dispatch received %d takes for the cancelled slot, want %d", takes, tc.wantTakes)
			}
		})
	}
}

type cancelledSlotTestClient struct {
	taskConfirmationTestClient
	take func(string, string, dispatch.TaskTake) (dispatch.TaskGrant, error)
}

func (c *cancelledSlotTestClient) TakeTask(_ context.Context, issue, task string, input dispatch.TaskTake) (dispatch.TaskGrant, error) {
	return c.take(issue, task, input)
}

func TestTaskReleaseClosesBeforeStopAndStaysClosedAfterDurableEnd(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	r := newIssueRig(t)
	r.sup.store, r.sup.deps.Store = st, st
	take, err := st.ReserveTaskTake(ctx, custodyTestIssue, "build", 5)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
		t.Fatal(err)
	}
	client := &taskReleaseTestClient{
		taskConfirmationTestClient: taskConfirmationTestClient{team: take.TeamRun, acceptedRevision: 6},
		store:                      st, runtime: r.rt,
	}
	w := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: "legion", outbox: &outbox{supervisor: r.sup}}
	snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true,
		Attempts: []dispatch.WorkflowAttempt{{ID: custodyTestAttempt, TaskKey: "build", TeamRun: take.TeamRun,
			Definition: dispatch.WorkflowTask{ID: "build", Role: "implementer"},
			Launches:   []dispatch.WorkflowLaunch{{Number: 1}}}}}
	slot := dispatch.WorkflowTaskSlot{Key: "build", TeamRun: take.TeamRun, Attempt: custodyTestAttempt, LaunchReady: true, ReadinessRevision: 6}
	if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil {
		t.Fatal(err)
	}
	initial, found, err := st.LatestTaskLaunch(ctx, snapshot.Issue, slot.Key, slot.Attempt)
	if err != nil || !found || initial.ProcessGeneration == 0 || initial.ProcessLocator == nil {
		t.Fatalf("initial exact launch = %+v, found %t, %v", initial, found, err)
	}
	r.rt.HoldStop(func(loc runtime.Locator) {
		if client.closed == nil || loc.Claim != initial.Claim || loc.Incarnation != initial.ProcessLocator.Incarnation {
			t.Errorf("stop = %s at %q, closed %t, want %s at %q after closing custody",
				loc.Claim, loc.Incarnation, client.closed != nil, initial.Claim, initial.ProcessLocator.Incarnation)
		}
	})
	r.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Uncertain})
	if err := w.releaseSelectedTask(ctx, snapshot, slot); err == nil || client.opened || client.closed == nil {
		t.Fatalf("release while the process end is unknown = %v, closed %v, opened %v", err, client.closed != nil, client.opened)
	}
	if stopped := r.rt.CallsOf("Stop"); len(stopped) != 1 {
		t.Fatalf("release made %d stop requests, want one before the uncertain probe", len(stopped))
	}
	slot.ClosedAt, slot.ReleaseID = client.closed, custodyTestRelease
	if ended, err := w.closedTaskGrantEnded(ctx, snapshot, slot); err != nil || ended {
		t.Fatalf("an uncertain process end let the issue resume: ended %t, %v", ended, err)
	}
	r.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
	w = &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: "legion", outbox: &outbox{supervisor: r.sup}}
	if err := w.releaseSelectedTask(ctx, snapshot, slot); err != nil {
		t.Fatalf("observe the stopped process after restart: %v", err)
	}
	launch, found, err := st.LatestTaskLaunch(ctx, snapshot.Issue, slot.Key, slot.Attempt)
	if err != nil || !found || launch.TaskLaunch != initial.TaskLaunch || launch.BindingID != initial.BindingID ||
		launch.ProcessGeneration != initial.ProcessGeneration || launch.EndedAt == nil {
		t.Fatalf("the closed task's exact launch did not record its observed process end: %+v, found %t, %v", launch, found, err)
	}
	if ended, err := w.closedTaskGrantEnded(ctx, snapshot, slot); err != nil || !ended {
		t.Fatalf("the exact durable end did not let the issue resume: ended %t, %v", ended, err)
	}
	if client.opened {
		t.Fatal("ordinary reconciliation opened the task after recording its process end without an authorized Open")
	}
}

func TestOutsideTaskDoesNotOpenAfterLegacyCloseOmitsARetiredLaunch(t *testing.T) {
	t.Parallel()
	const issue, task = "LEGION-210", "build"
	closedAt := time.Now()
	var opens atomic.Int32
	var upgraded atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/issues/" + issue + "/tasks/" + task + "/release/close":
			// The former Close counted a date-only retired launch as already ended.
			body := map[string]any{"task": task, "release_id": custodyTestRelease, "closed_at": closedAt, "launches": []any{}}
			if upgraded.Load() {
				body["scope_end_census"] = true
			}
			writeOutsideTaskTestJSON(t, w, body)
		case "/api/v2/issues/" + issue + "/tasks/" + task + "/release/open":
			opens.Add(1)
			writeOutsideTaskTestJSON(t, w, map[string]any{"task": task, "release_id": custodyTestRelease})
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	client := dispatch.New(server.URL, 1, server.Client().Transport)
	work := &workflowRuntime{}
	tryOpen := func() error {
		closed, owned, err := closeOwnedOutsideTaskGrant(t.Context(), client, issue, dispatch.WorkflowTaskSlot{
			Key: task, Attempt: custodyTestAttempt, TeamRun: "older-team",
		}, custodyTestRelease)
		if err != nil || !owned {
			return err
		}
		return work.openEndedTaskGrant(t.Context(), client, issue, "older-team", closed)
	}
	if err := tryOpen(); err == nil || opens.Load() != 0 {
		t.Fatalf("legacy Close permitted %d Open requests: %v", opens.Load(), err)
	}
	upgraded.Store(true)
	if err := tryOpen(); err != nil || opens.Load() != 1 {
		t.Fatalf("the confirmed empty census did not permit exactly one Open: %d requests, %v", opens.Load(), err)
	}
}

func TestOutsideTaskOpenRetriesTheExactExecutionEndAfterLosingTheReply(t *testing.T) {
	t.Parallel()
	t.Run("active", func(t *testing.T) { checkOutsideTaskOpenAfterLosingExecutionEndReply(t, false) })
	t.Run("retired", func(t *testing.T) { checkOutsideTaskOpenAfterLosingExecutionEndReply(t, true) })
}

func checkOutsideTaskOpenAfterLosingExecutionEndReply(t *testing.T, retired bool) {
	t.Helper()
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	team, err := st.ReserveTaskTake(ctx, custodyTestIssue, "@plan", 1)
	if err != nil {
		t.Fatal(err)
	}
	worker, err := claim.NewToken("legion", custodyTestIssue, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.AdmitTaskClaim(ctx, supervise.Claim{Token: worker, Issue: custodyTestIssue, Project: "legion",
		Tree: custodyTestIssue, Role: claim.RoleImplementer, State: supervise.StateQueued}); err != nil {
		t.Fatal(err)
	}
	const source = "LEGION-210"
	key := claim.TaskLaunch{Issue: source, Task: "build", Attempt: custodyTestAttempt, Launch: 1}
	saved, err := st.ReserveTaskLaunch(ctx, key, team.TeamRun, worker)
	if err != nil {
		t.Fatal(err)
	}
	parkedAt := time.Now().UTC().Truncate(time.Microsecond)
	if _, err := st.Pool().Exec(ctx, `update task_agent_launches set ended_at = $2 where binding_id = $1::uuid`,
		saved.BindingID, parkedAt); err != nil {
		t.Fatal(err)
	}
	closed := dispatch.TaskRelease{Task: key.Task, ReleaseID: custodyTestRelease, ClosedAt: &parkedAt,
		Launches: []dispatch.TaskLaunchEnd{}, ScopeEndCensus: true}
	var wantOpen []dispatch.TaskLaunchEnd
	census := []dispatch.TaskLaunchEnd{{Attempt: key.Attempt, Number: key.Launch}}
	if retired {
		closed.RetiredWithoutEnd = census
	} else {
		closed.Launches = census
		wantOpen = []dispatch.TaskLaunchEnd{{Attempt: key.Attempt, Number: key.Launch, BindingID: saved.BindingID}}
	}
	var mu sync.Mutex
	var puts, opens int
	var published *report.TaskScopeEnd
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.Method + " " + r.URL.Path {
		case "PUT /api/v2/issues/" + source + "/runs/" + custodyTestAttempt + "/launches/1/execution":
			var input report.LaunchExecution
			if err := json.NewDecoder(r.Body).Decode(&input); err != nil || input.TeamRun != team.TeamRun ||
				input.BindingID != saved.BindingID || input.EndedAt != nil || input.ExecutionModel != nil ||
				input.ScopeEnd == nil || input.ScopeEnd.Kind != report.TaskScopeNotStarted || input.ScopeEnd.Generation != 0 ||
				input.ScopeEnd.Session != "" || input.ScopeEnd.At.Before(parkedAt) {
				t.Errorf("scope end = %+v, %v, want the exact parked no-start proof", input, err)
				w.WriteHeader(http.StatusConflict)
				return
			}
			puts++
			if published == nil {
				published = input.ScopeEnd
			} else if published.Kind != input.ScopeEnd.Kind || !published.At.Equal(input.ScopeEnd.At) {
				t.Errorf("scope proof changed on replay: %+v to %+v", published, input.ScopeEnd)
			}
			if puts == 2 {
				writeOutsideTaskTestJSON(t, w, struct{}{})
				return
			}
			writeOutsideTaskTestJSON(t, w, report.LaunchExecutionReceipt{ScopeEnd: input.ScopeEnd})
		case "POST /api/v2/issues/" + source + "/tasks/build/release/open":
			opens++
			var input dispatch.TaskReleaseOpen
			if err := json.NewDecoder(r.Body).Decode(&input); err != nil || puts != 3 || input.TeamRun != team.TeamRun ||
				input.ReleaseID != custodyTestRelease || input.Ended == nil || !slices.Equal(input.Ended, wantOpen) {
				t.Errorf("Open after %d execution writes = %+v, %v", puts, input, err)
				w.WriteHeader(http.StatusConflict)
				return
			}
			writeOutsideTaskTestJSON(t, w, dispatch.TaskRelease{Task: key.Task, ReleaseID: custodyTestRelease})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	loss := &lostTakeResponse{RoundTripper: server.Client().Transport}
	first := dispatch.New(server.URL, 1, loss)
	work := &workflowRuntime{bootStore: st, dispatch: first}
	if err := work.openEndedTaskGrant(ctx, first, source, team.TeamRun, closed); !errors.Is(err, io.ErrUnexpectedEOF) || !loss.lost {
		t.Fatalf("Open with a lost execution end response returned %v", err)
	}
	after, err := st.ReadTaskLaunch(ctx, key, team.TeamRun)
	if err != nil || after.ScopeEnd == nil || after.ScopeEnd.Kind != report.TaskScopeNotStarted || after.ScopeEnd.At.Before(parkedAt) ||
		after.ExecutionEndedAt == nil || !after.ExecutionEndedAt.Equal(parkedAt) {
		t.Fatalf("read the distinct durable no-start proof after response loss: %+v, %v", after, err)
	}
	retry := dispatch.New(server.URL, 1, server.Client().Transport)
	restarted := &workflowRuntime{bootStore: st, dispatch: retry}
	err = restarted.openEndedTaskGrant(ctx, retry, source, team.TeamRun, closed)
	mu.Lock()
	prematureOpens := opens
	mu.Unlock()
	if err == nil || prematureOpens != 0 {
		t.Fatalf("the old server's empty reply permitted %d Open requests: %v", prematureOpens, err)
	}
	if err := restarted.openEndedTaskGrant(ctx, retry, source, team.TeamRun, closed); err != nil {
		t.Fatalf("replay the original execution end and Open after restart: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if puts != 3 || opens != 1 {
		t.Fatalf("Dispatch received %d execution writes and %d Opens, want 3 and 1", puts, opens)
	}
}

type taskReleaseTestClient struct {
	taskConfirmationTestClient
	store   *store.Store
	runtime *fake.Runtime
	closed  *time.Time
	opened  bool
}

const custodyTestRelease = "fda2cdc3-c540-4f30-bc4a-b55db73bf40c"

func (c *taskReleaseTestClient) CloseTaskRelease(_ context.Context, issue, task string, input dispatch.TaskReleaseClose) (dispatch.TaskRelease, error) {
	if issue != custodyTestIssue || task != "build" || input.TeamRun != c.team || input.Attempt != custodyTestAttempt {
		return dispatch.TaskRelease{}, errors.New("wrong custody requested for release")
	}
	if c.closed == nil {
		if stopped := c.runtime.CallsOf("Stop"); len(stopped) != 0 {
			return dispatch.TaskRelease{}, errors.New("the daemon stopped the process before asking Dispatch to close custody")
		}
		closed := time.Now()
		c.closed = &closed
	}
	return dispatch.TaskRelease{Task: task, ReleaseID: custodyTestRelease, ClosedAt: c.closed,
		Launches: []dispatch.TaskLaunchEnd{{Attempt: custodyTestAttempt, Number: 1}}}, nil
}

func (c *taskReleaseTestClient) OpenTaskRelease(ctx context.Context, issue, task string, input dispatch.TaskReleaseOpen) (dispatch.TaskRelease, error) {
	if issue != custodyTestIssue || task != "build" || input.TeamRun != c.team ||
		input.ReleaseID != custodyTestRelease || len(input.Ended) != 1 {
		return dispatch.TaskRelease{}, errors.New("the release has no exact proof for the confirmed launch")
	}
	launch, found, err := c.store.LatestTaskLaunch(ctx, issue, task, custodyTestAttempt)
	if err != nil || !found || launch.EndedAt == nil {
		return dispatch.TaskRelease{}, errors.New("the daemon opened custody before the process end was durable")
	}
	if input.Ended[0] != (dispatch.TaskLaunchEnd{Attempt: custodyTestAttempt, Number: 1, BindingID: launch.BindingID}) {
		return dispatch.TaskRelease{}, errors.New("the release did not attest the recorded launch binding")
	}
	c.opened = true
	return dispatch.TaskRelease{Task: task, ReleaseID: custodyTestRelease}, nil
}

type taskConfirmationTestClient struct {
	dispatch.Client
	dispatch.TaskWorkflowClient
	team             string
	acceptedRevision int64
	confirmations    int
	reviewBase       string
}

func (c *taskConfirmationTestClient) ConfirmTaskLaunch(_ context.Context, issue, attempt string, number uint64, binding report.Binding) (report.Confirmation, error) {
	if issue != custodyTestIssue || attempt != custodyTestAttempt || number != 1 || binding.TeamRun != c.team ||
		binding.BindingID == "" || binding.ReadinessRevision != c.acceptedRevision {
		return report.Confirmation{}, &dispatch.Error{Status: http.StatusConflict}
	}
	c.confirmations++
	return report.Confirmation{ReportWriteRoute: "reports", ReviewBase: c.reviewBase,
		Placement: &report.Placement{Workspace: "issue", PlaceKey: custodyTestIssue,
			Repository: binding.Repository, PullRequest: binding.PullRequest, Revision: binding.Revision}}, nil
}
