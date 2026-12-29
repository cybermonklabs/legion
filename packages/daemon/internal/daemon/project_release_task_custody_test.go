package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

const releaseCustodyOperator = "project-release-operator"
const releaseCustodySession = "session-release-worker"

type projectReleaseCustodyFixture struct {
	t          *testing.T
	store      *store.Store
	rig        *issueRig
	pods       *releasePods
	launch     store.SavedTaskLaunch
	client     *dispatch.HTTPClient
	handler    http.Handler
	closed     atomic.Bool
	opened     atomic.Bool
	closeID    atomic.Pointer[string]
	closeAt    time.Time
	outage     bool
	secondTask bool
	retired    atomic.Bool
	joined     atomic.Bool
}

func newProjectReleaseCustodyFixture(t *testing.T, withPod, outage bool) *projectReleaseCustodyFixture {
	t.Helper()
	return newProjectReleaseCustodyFixtureFor(t, withPod, outage, "build", claim.RoleImplementer)
}

func newProjectReleaseCustodyFixtureFor(t *testing.T, withPod, outage bool, task string, role claim.Role) *projectReleaseCustodyFixture {
	t.Helper()
	st := taskCustodyTestStore(t)
	rig := newIssueRig(t)
	rig.sup.store, rig.sup.deps.Store = st, st
	take, err := st.ReserveTaskTake(t.Context(), custodyTestIssue, task, 5)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskTake(t.Context(), take, custodyTestAttempt); err != nil {
		t.Fatal(err)
	}
	worker := mustClaimToken(t, custodyTestIssue, role)
	key := claim.TaskLaunch{Issue: custodyTestIssue, Task: task, Attempt: custodyTestAttempt, Launch: 1}
	launch, err := st.ReserveTaskLaunch(t.Context(), key, take.TeamRun, worker)
	if err != nil {
		t.Fatal(err)
	}
	pods := &releasePods{}
	if withPod {
		pods.sandboxes = []runtime.ProjectSandbox{{Name: "issue-pod", Kind: runtime.ProjectSandboxIssue,
			Issue: custodyTestIssue, Tree: custodyTestIssue, PodUID: "uid-release-pod", ConfiguredImage: true}}
	}
	fixture := &projectReleaseCustodyFixture{t: t, store: st, rig: rig, pods: pods, launch: launch, outage: outage, closeAt: time.Now()}
	dispatchServer := httptest.NewServer(http.HandlerFunc(fixture.dispatchRequest))
	t.Cleanup(dispatchServer.Close)
	fixture.client = dispatch.New(dispatchServer.URL, 1, dispatchServer.Client().Transport)
	mark := &projectRelease{}
	s := &supervision{cfg: config.Config{Project: "LEGION", PodUpdateGrace: time.Second, WorkerStopTimeout: 2 * time.Second},
		log: quietLogger(), plan: plan{project: rig.project, release: mark}, supervisor: rig.sup,
		runtime: releasePodRuntime{Runtime: rig.rt, releasePods: pods}}
	w := &workflowRuntime{bootStore: st, dispatch: fixture.client, projectID: rig.project, dispatchProject: "LEGION",
		outbox: &outbox{pool: st.Pool(), supervisor: rig.sup, records: record.NewStore(), dispatchProject: "LEGION"}}
	releaser := newProjectReleaser(s, st, w)
	releaser.ctx = t.Context()
	fixture.handler = api.NewServer("127.0.0.1", 0, api.Options{
		Supervisor: rig.sup, BootTokens: api.NewBootTokens(st), Project: rig.project, DispatchProject: "LEGION",
		OperatorToken: releaseCustodyOperator, Controller: st, Trees: st, Releaser: rig.rt, Pool: st.Pool(),
		Record: record.NewStore(), Log: quietLogger(), ProjectRelease: releaser,
	}).Handler
	return fixture
}

func (f *projectReleaseCustodyFixture) dispatchRequest(w http.ResponseWriter, r *http.Request) {
	const issuePath = "/api/v2/issues/" + custodyTestIssue
	taskPath := issuePath + "/tasks/" + f.launch.Task + "/release"
	var answer any
	switch r.Method + " " + r.URL.Path {
	case "GET " + issuePath + "/workflow":
		if f.outage {
			http.Error(w, "the task custody service is unavailable", http.StatusServiceUnavailable)
			return
		}
		slot := dispatch.WorkflowTaskSlot{Key: f.launch.Task, TeamRun: f.launch.TeamRun, Attempt: custodyTestAttempt}
		if id := f.closeID.Load(); id != nil && !f.opened.Load() {
			slot.ClosedAt, slot.ReleaseID = &f.closeAt, *id
		}
		snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true,
			Tasks: []dispatch.WorkflowTaskSlot{slot, {Key: "outside", TeamRun: "another-team", Attempt: "another-attempt"}},
			Attempts: []dispatch.WorkflowAttempt{{ID: custodyTestAttempt, TaskKey: f.launch.Task, TeamRun: f.launch.TeamRun,
				Launches: []dispatch.WorkflowLaunch{{Number: 1, Retired: f.retired.Load()}}}}}
		if f.launch.Task == "@plan" {
			snapshot.PlanTask, snapshot.Tasks = &slot, nil
		}
		if f.secondTask {
			snapshot.Tasks = append(snapshot.Tasks, dispatch.WorkflowTaskSlot{Key: "test", TeamRun: f.launch.TeamRun, Attempt: "second-attempt"})
			snapshot.Attempts = append(snapshot.Attempts, dispatch.WorkflowAttempt{ID: "second-attempt", TaskKey: "test", TeamRun: f.launch.TeamRun})
		}
		if f.joined.Load() {
			snapshot.Attempts = append(snapshot.Attempts, dispatch.WorkflowAttempt{ID: releaseJoinedAttempt, TaskKey: "build",
				TeamRun: f.launch.TeamRun, Launches: []dispatch.WorkflowLaunch{{Number: 1}}})
		}
		answer = snapshot
	case "POST " + issuePath + "/tasks/test/release/close-exact":
		http.Error(w, "the second Close was refused", http.StatusConflict)
		return
	case "POST " + taskPath + "/close", "POST " + taskPath + "/close-exact":
		var closeBody report.TaskExactCloseInput
		if err := json.NewDecoder(r.Body).Decode(&closeBody); err != nil || closeBody.TeamRun != f.launch.TeamRun ||
			closeBody.Attempt != custodyTestAttempt || closeBody.ReleaseID == "" {
			f.t.Errorf("close custody = %+v, %v", closeBody, err)
			w.WriteHeader(http.StatusConflict)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/close-exact") {
			want := []report.TaskExactReleaseLaunch{{Attempt: custodyTestAttempt, Number: 1, BindingID: f.launch.BindingID}}
			operation, intent, err := f.store.ReadProjectTaskReleaseIntent(r.Context(), f.rig.project, closeBody.ReleaseID)
			if err != nil || operation == 0 || intent.ReleaseID != closeBody.ReleaseID || !slices.Equal(want, closeBody.ExpectedLaunches) {
				f.t.Errorf("exact Close arrived without its original durable inventory: operation %d, error %v", operation, err)
				w.WriteHeader(http.StatusConflict)
				return
			}
		}
		f.pods.mu.Lock()
		deleted := len(f.pods.deleted)
		f.pods.mu.Unlock()
		if deleted != 0 {
			f.t.Error("the pod was deleted before its task closed")
		}
		f.closed.Store(true)
		f.closeID.CompareAndSwap(nil, &closeBody.ReleaseID)
		answer = dispatch.TaskRelease{Task: f.launch.Task, ReleaseID: *f.closeID.Load(), ClosedAt: &f.closeAt, ScopeEndCensus: true,
			Launches: []dispatch.TaskLaunchEnd{{Attempt: custodyTestAttempt, Number: 1, BindingID: f.launch.BindingID}}}
	case "POST " + taskPath + "/open":
		var open dispatch.TaskReleaseOpen
		wantEnded := []dispatch.TaskLaunchEnd{{Attempt: custodyTestAttempt, Number: 1, BindingID: f.launch.BindingID}}
		if f.retired.Load() {
			wantEnded = wantEnded[:0]
		}
		id := f.closeID.Load()
		if err := json.NewDecoder(r.Body).Decode(&open); err != nil || id == nil || open.TeamRun != f.launch.TeamRun ||
			open.ReleaseID != *id || !slices.Equal(open.Ended, wantEnded) {
			f.t.Errorf("open custody = %+v, %v, without its exact close and launch", open, err)
			w.WriteHeader(http.StatusConflict)
			return
		}
		launch, err := f.store.ReadTaskLaunch(r.Context(), f.launch.TaskLaunch, f.launch.TeamRun)
		if err != nil || launch.EndedAt == nil || launch.BindingID != f.launch.BindingID {
			f.t.Errorf("open before exact task end was durable: %+v, %v", launch, err)
			w.WriteHeader(http.StatusConflict)
			return
		}
		if f.opened.Swap(true) {
			f.t.Error("opened the same project release twice")
		}
		answer = dispatch.TaskRelease{Task: f.launch.Task, ReleaseID: *id}
	case "GET " + issuePath + "/runs/" + custodyTestAttempt + "/launches/1":
		if r.URL.Query().Get("task") != "build" || r.Header.Get("X-Dispatch-Task-Session") != releaseCustodySession ||
			r.Header.Get("X-Dispatch-Task-Binding") != f.launch.BindingID || r.Header.Get("X-Dispatch-Task-Team") != f.launch.TeamRun {
			f.t.Errorf("eligibility of another launch: %s", r.URL)
			w.WriteHeader(http.StatusConflict)
			return
		}
		answer = map[string]bool{"eligible": !f.closed.Load()}
	default:
		f.t.Errorf("unexpected Dispatch request %s %s", r.Method, r.URL)
		http.NotFound(w, r)
		return
	}
	if err := json.NewEncoder(w).Encode(answer); err != nil {
		f.t.Error(err)
	}
}

func (f *projectReleaseCustodyFixture) process(state supervise.ClaimState, saveLocator bool) (supervise.Claim, runtime.Locator) {
	return f.processLaunch(f.launch, claim.RoleImplementer, state, saveLocator)
}

func (f *projectReleaseCustodyFixture) processLaunch(launch store.SavedTaskLaunch, role claim.Role, state supervise.ClaimState, saveLocator bool) (supervise.Claim, runtime.Locator) {
	f.t.Helper()
	ctx := f.t.Context()
	life, err := f.store.OpenTreeLifecycle(ctx, f.rig.project, custodyTestIssue, treelifecycle.AuthorityWorkflow)
	if err != nil {
		f.t.Fatal(err)
	}
	boot := "project-release-worker-boot-" + string(launch.Claim)
	c := supervise.Claim{Token: launch.Claim, Project: f.rig.project, Tree: custodyTestIssue, TreeEpoch: life.Epoch,
		Issue: custodyTestIssue, Role: role, State: state, Generation: 1, BootTokenHash: supervise.HashBootToken(boot)}
	loc, err := f.rig.rt.Spawn(ctx, runtime.SpawnSpec{Claim: c.Token, Project: c.Project, Tree: c.Tree, Issue: c.Issue,
		Role: c.Role, Generation: c.Generation, BootToken: boot})
	if err != nil {
		f.t.Fatal(err)
	}
	if saveLocator {
		c.Locator, c.Session = &loc, releaseCustodySession
		if role != claim.RoleImplementer {
			c.Session += "-" + string(role)
		}
	}
	if _, err := f.store.PutClaim(ctx, c); err != nil {
		f.t.Fatal(err)
	}
	if err := f.store.BindTaskProcess(ctx, launch, c.Generation); err != nil {
		f.t.Fatal(err)
	}
	if saveLocator {
		if err := f.store.RecordTaskSession(ctx, launch, c.Session); err != nil {
			f.t.Fatal(err)
		}
		if _, _, err := createPinnedForTest(f.t, f.rig.sup, ctx, c); err != nil {
			f.t.Fatal(err)
		}
	}
	return c, loc
}

func (f *projectReleaseCustodyFixture) request(method, token string) *httptest.ResponseRecorder {
	request := httptest.NewRequestWithContext(f.t.Context(), method, api.ProjectReleaseRoute, nil)
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	response := httptest.NewRecorder()
	f.handler.ServeHTTP(response, request)
	return response
}

func (f *projectReleaseCustodyFixture) start() {
	f.t.Helper()
	if response := f.request(http.MethodPost, releaseCustodyOperator); response.Code != http.StatusAccepted {
		f.t.Fatalf("start project release = %d %s", response.Code, response.Body)
	}
}

func (f *projectReleaseCustodyFixture) result() api.ProjectReleaseResponse {
	f.t.Helper()
	var result api.ProjectReleaseResponse
	testwait.WithinPolling(f.t, 8*time.Second, 25*time.Millisecond, "the project release to finish", func() bool {
		response := f.request(http.MethodGet, releaseCustodyOperator)
		result = api.ProjectReleaseResponse{}
		if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil || response.Code != http.StatusOK {
			f.t.Fatalf("read project release = %d %s, %v", response.Code, response.Body, err)
		}
		return result.FinishedAt != nil
	})
	return result
}

func TestProjectReleaseClosesTaskBeforeItsOldLaunchCanReenter(t *testing.T) {
	t.Parallel()
	f := newProjectReleaseCustodyFixture(t, false, false)
	f.process(supervise.StateReady, true)
	eligible := func(want bool) {
		t.Helper()
		got, err := f.client.TaskLaunchEligible(t.Context(), f.launch.TaskLaunch, releaseCustodySession, f.launch.TaskLaunchProof)
		if err != nil || got != want {
			t.Errorf("old launch eligible = %t, %v, want %t", got, err, want)
		}
	}
	eligible(true)
	entered := make(chan runtime.Locator, 1)
	unblock := make(chan struct{})
	resume := sync.OnceFunc(func() { close(unblock) })
	t.Cleanup(resume)
	var firstStop sync.Once
	f.rig.rt.HoldStop(func(loc runtime.Locator) {
		firstStop.Do(func() {
			entered <- loc
			<-unblock
		})
	})
	f.rig.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
	f.start()
	loc := testwait.ReceiveWithin(t, 5*time.Second, "the old launch reaching stop", "the test holds the old process here", entered)
	if loc.Claim != f.launch.Claim {
		t.Fatalf("first process stopped = %s, want %s", loc.Claim, f.launch.Claim)
	}
	eligible(false)
	if f.opened.Load() {
		t.Error("custody reopened while the exact old process was still running")
	}
	resume()
	f.result()
	if !f.opened.Load() {
		t.Fatal("custody did not reopen after the exact process ended")
	}
	launches, err := f.store.TaskLaunches(t.Context(), custodyTestIssue, "build")
	if err != nil || len(launches) != 1 || launches[0].BindingID != f.launch.BindingID || launches[0].EndedAt == nil {
		t.Fatalf("saved launches after release = %+v, %v, want just the original ended binding", launches, err)
	}
}

func TestProjectReleaseRecoversABoundProcessBeforeEndingItsClaim(t *testing.T) {
	t.Parallel()
	f := newProjectReleaseCustodyFixture(t, false, false)
	c, process := f.process(supervise.StateLaunching, false)
	saved, err := f.store.ReadTaskLaunch(t.Context(), f.launch.TaskLaunch, f.launch.TeamRun)
	if err != nil || saved.ProcessGeneration != c.Generation || saved.ProcessLocator != nil {
		t.Fatalf("the bound launch should have a generation and no saved locator before release: %+v, %v", saved, err)
	}
	f.start()
	f.result()
	saved, err = f.store.ReadTaskLaunch(t.Context(), f.launch.TaskLaunch, f.launch.TeamRun)
	if err != nil || !f.opened.Load() || saved.EndedAt == nil || saved.ProcessLocator == nil ||
		saved.ProcessLocator.Incarnation != process.Incarnation {
		t.Fatalf("release must recover and end the exact bound process before opening: %+v, %v, opened %t", saved, err, f.opened.Load())
	}
	after, found, err := f.store.ReadClaim(t.Context(), c.Token)
	if err != nil || !found || after.Generation != c.Generation || !after.ProjectReleased() {
		t.Fatalf("release must keep the exact claim's queued stop for the next boot: %+v, found %t, %v", after, found, err)
	}
}

func TestProjectReleaseClosesTaskWhenThePodStopSetIsEmpty(t *testing.T) {
	t.Parallel()
	f := newProjectReleaseCustodyFixture(t, true, false)
	f.start()
	result := f.result().Result
	if len(result.Claims) != 0 {
		t.Fatalf("release stop set = %+v, want empty", result.Claims)
	}
	if len(result.Sandboxes) != 1 || result.Sandboxes[0].Outcome == api.ReleaseLeft || !f.opened.Load() {
		t.Fatalf("release of a pod without eligible claims = %+v, task opened %t", result, f.opened.Load())
	}
	f.pods.mu.Lock()
	defer f.pods.mu.Unlock()
	if !slices.Equal(f.pods.deleted, []string{custodyTestIssue}) {
		t.Errorf("deleted pods = %v, want the issue pod exactly once", f.pods.deleted)
	}
}

func TestProjectReleaseLeavesTaskAndPodWhenCustodyIsUnavailable(t *testing.T) {
	t.Parallel()
	f := newProjectReleaseCustodyFixture(t, true, true)
	f.process(supervise.StateReady, true)
	if response := f.request(http.MethodPost, ""); response.Code != http.StatusForbidden {
		t.Fatalf("release without operator authorization = %d %s", response.Code, response.Body)
	}
	f.start()
	result := f.result().Result
	if len(result.Sandboxes) != 1 || result.Sandboxes[0].Outcome != api.ReleaseLeft ||
		!strings.Contains(result.Sandboxes[0].Reason, custodyTestIssue) {
		t.Fatalf("release with unreadable task custody = %+v, want the pod left with the issue's reason", result)
	}
	f.pods.mu.Lock()
	defer f.pods.mu.Unlock()
	if len(f.pods.deleted) != 0 || len(f.rig.rt.CallsOf("Stop")) != 0 || f.closed.Load() || f.opened.Load() {
		t.Fatal("release without custody authority changed a process, pod or task grant")
	}
}

func TestOrdinaryRestartAdoptsTaskWithoutClosingItsCustody(t *testing.T) {
	t.Parallel()
	f := newProjectReleaseCustodyFixture(t, false, false)
	c, original := f.process(supervise.StateLaunching, false)
	ctx := t.Context()
	unfinished, err := f.rig.sup.restore(ctx, []supervise.Claim{c})
	if err != nil || len(unfinished) != 1 {
		t.Fatalf("restore after restart = %v, %v, want one unfinished process", unfinished, err)
	}
	boot := &supervision{log: quietLogger(), supervisor: f.rig.sup, runtime: f.rig.rt}
	if refused := boot.launchUnfinished(ctx, waitingLaunches(unfinished)); len(refused) != 0 {
		t.Fatalf("restart refused to adopt the old process: %v", refused)
	}
	claimAfterBoot, found, err := f.store.ReadClaim(ctx, c.Token)
	if err != nil || !found || claimAfterBoot.Locator == nil || claimAfterBoot.Locator.Incarnation != original.Incarnation {
		t.Fatalf("recovered claim = %+v, found %t, %v, want process %s", claimAfterBoot, found, err, original.Incarnation)
	}
	if calls := f.rig.rt.CallsOf("Spawn"); len(calls) != 1 || f.closed.Load() || f.opened.Load() {
		t.Fatalf("restart left %d spawns, task closed %t, opened %t", len(calls), f.closed.Load(), f.opened.Load())
	}
	if response := f.request(http.MethodGet, releaseCustodyOperator); response.Code != http.StatusNotFound {
		t.Fatalf("ordinary restart recorded a release: %d %s", response.Code, response.Body)
	}
}

func TestBootResumesOnlyTheCloseOwnedByARecordedProjectRelease(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		own    bool
		intent bool
	}{
		{name: "the interrupted project release", own: true, intent: true},
		{name: "a legacy close without exact intent", own: true},
		{name: "a separate task stop"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newProjectReleaseCustodyFixture(t, false, false)
			worker, loc := f.process(supervise.StateReady, true)
			ctx := t.Context()
			run, _, err := f.store.StartProjectRelease(ctx, "LEGION", time.Now, time.Minute)
			if err != nil {
				t.Fatal(err)
			}
			before, err := f.client.WorkflowSnapshot(ctx, custodyTestIssue)
			if err != nil {
				t.Fatal(err)
			}
			slot := before.Tasks[0]
			releaseID := custodyTestRelease
			if tc.own {
				releaseID = taskReleaseID("project", run.ID, custodyTestIssue, custodyTestIssue, slot)
			}
			if tc.intent {
				intent := store.ProjectTaskReleaseIntent{Issue: custodyTestIssue, Task: slot.Key, TeamRun: slot.TeamRun,
					Attempt: slot.Attempt, ReleaseID: releaseID, Launches: []store.ProjectTaskReleaseLaunch{{
						Attempt: slot.Attempt, Number: 1, BindingID: f.launch.BindingID, Claim: worker.Token,
						Session: worker.Session, Tree: worker.Tree, Generation: worker.Generation, Locator: &loc,
					}}}
				if err := f.store.RecordProjectTaskReleaseIntent(ctx, f.rig.project, run.ID, intent); err != nil {
					t.Fatal(err)
				}
				if _, err := closeProjectTaskExact(ctx, f.client, intent); err != nil {
					t.Fatal(err)
				}
			} else if _, err := f.client.CloseTaskRelease(ctx, custodyTestIssue, slot.Key, dispatch.TaskReleaseClose{
				ReleaseID: releaseID, TeamRun: slot.TeamRun, Attempt: slot.Attempt,
			}); err != nil {
				t.Fatal(err)
			}
			if _, err := f.store.EndProjectReleasesAtBoot(ctx, f.rig.project, time.Now()); err != nil {
				t.Fatal(err)
			}
			if _, _, err := f.store.StartProjectRelease(ctx, "LEGION", time.Now, time.Minute); err != nil {
				t.Fatal(err)
			}
			if _, err := f.store.EndProjectReleasesAtBoot(ctx, f.rig.project, time.Now()); err != nil {
				t.Fatal(err)
			}
			stopped, err := readReleaseStoppedClaims(ctx, f.store, f.rig.project, nil, quietLogger())
			if err != nil {
				t.Fatal(err)
			}
			boot := &workflowRuntime{bootStore: f.store, dispatch: f.client, projectID: f.rig.project, dispatchProject: "LEGION",
				releaseStopped: stopped, outbox: &outbox{supervisor: f.rig.sup}}
			snapshot, err := f.client.WorkflowSnapshot(ctx, custodyTestIssue)
			if err != nil {
				t.Fatal(err)
			}
			f.rig.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
			if err := boot.releaseSelectedTask(ctx, snapshot, snapshot.Tasks[0]); err != nil {
				t.Fatal(err)
			}
			if f.opened.Load() {
				t.Fatal("process teardown opened the standing release")
			}
			if err := boot.resumeProjectTaskReleases(ctx, f.client, snapshot); err != nil {
				t.Fatal(err)
			}
			if f.opened.Load() != tc.intent {
				t.Fatalf("the recorded project operation opened custody = %t, want %t", f.opened.Load(), tc.intent)
			}
			if tc.own && !tc.intent && len(f.rig.rt.CallsOf("Stop")) != 0 {
				t.Fatal("the legacy project Close without exact intent reached the worker")
			}
		})
	}
}

func TestProjectTaskOpenRefusesConfirmedLaunchWithoutLocalProof(t *testing.T) {
	t.Parallel()
	f := newProjectReleaseCustodyFixture(t, false, false)
	w := &workflowRuntime{bootStore: f.store, outbox: &outbox{supervisor: f.rig.sup}}
	closed := dispatch.TaskRelease{Task: "build", ReleaseID: custodyTestRelease, ClosedAt: &f.closeAt,
		Launches: []dispatch.TaskLaunchEnd{{Attempt: custodyTestAttempt, Number: 2}}}
	err := w.openTaskGrant(t.Context(), f.client, custodyTestIssue, f.launch.TeamRun, closed)
	if !errors.Is(err, store.ErrTaskCustodyChanged) || f.opened.Load() {
		t.Fatalf("release without a durable local row returned %v and opened = %t", err, f.opened.Load())
	}
}

func TestProjectReleaseDoesNotFallBackToOrdinaryClose(t *testing.T) {
	t.Parallel()
	f, r, run, pod, _ := forcedReleaseCustody(t)
	var exact, ordinary atomic.Int32
	old := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodPost {
			switch req.URL.Path {
			case "/api/v2/issues/" + custodyTestIssue + "/tasks/build/release/close-exact":
				exact.Add(1)
				http.NotFound(w, req)
				return
			case "/api/v2/issues/" + custodyTestIssue + "/tasks/build/release/close":
				ordinary.Add(1)
			}
		}
		f.dispatchRequest(w, req)
	}))
	t.Cleanup(old.Close)
	r.taskWorkflow.dispatch = dispatch.New(old.URL, 1, old.Client().Transport)
	f.rig.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
	if _, err := r.stopPodClaims(pg.Worker(t.Context(), pg.ClassSupervise), run, pod, nil); err == nil {
		t.Fatal("release succeeded against a server with no exact Close route")
	}
	if exact.Load() != 1 || ordinary.Load() != 0 || f.closed.Load() || len(f.rig.rt.CallsOf("Stop")) != 0 {
		t.Fatalf("legacy server: exact Close %d, ordinary Close %d, grant closed %t, STOPs %+v",
			exact.Load(), ordinary.Load(), f.closed.Load(), f.rig.rt.CallsOf("Stop"))
	}
}

const releaseJoinedAttempt = "00000000-0000-4000-8000-000000000111"

func TestProjectReleaseRestartsWithOnlyItsOriginalCloseIntent(t *testing.T) {
	t.Parallel()
	for _, scenario := range []struct {
		name    string
		partial bool
		retired bool
		joined  bool
	}{
		{name: "first Close committed but reply expired"},
		{name: "first Close committed and later Close failed", partial: true, retired: true},
		{name: "a joined launch entered outside the recorded Close", partial: true, joined: true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			f, r, run, pod, worker := forcedReleaseCustody(t)
			r.stopTimeout = 2 * time.Second
			f.secondTask = scenario.partial
			ctx, cancel := context.WithTimeout(pg.Worker(t.Context(), pg.ClassSupervise), 10*time.Second)
			defer cancel()
			var attempts, later atomic.Int32
			exactPath := "/api/v2/issues/" + custodyTestIssue + "/tasks/build/release/close-exact"
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if req.Method == http.MethodPost && req.URL.Path == exactPath && attempts.Add(1) == 1 && !scenario.partial {
					recorder := httptest.NewRecorder()
					f.dispatchRequest(recorder, req)
					if recorder.Code != http.StatusOK {
						t.Errorf("the expired reply fixture failed to commit Close: HTTP %d", recorder.Code)
					}
					<-req.Context().Done()
					return
				}
				if req.Method == http.MethodPost && strings.HasSuffix(req.URL.Path, "/tasks/test/release/close-exact") {
					later.Add(1)
				}
				f.dispatchRequest(w, req)
			}))
			t.Cleanup(server.Close)
			client := dispatch.New(server.URL, 1, server.Client().Transport)
			r.taskWorkflow.dispatch = client
			_, err := r.stopPodClaims(ctx, run, pod, nil)
			if err == nil || !f.closed.Load() || len(f.rig.rt.CallsOf("Stop")) != 0 || f.opened.Load() {
				t.Fatalf("interrupted release: error %v, closed %t, opened %t, STOPs %+v",
					err, f.closed.Load(), f.opened.Load(), f.rig.rt.CallsOf("Stop"))
			}
			if scenario.partial && later.Load() != 1 || !scenario.partial && !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("interruption did not occur at the selected Close boundary: later Close count %d, error %v", later.Load(), err)
			}
			key := claim.TaskLaunch{Issue: custodyTestIssue, Task: "build", Attempt: releaseJoinedAttempt, Launch: 1}
			other, err := f.store.ReserveTaskLaunch(ctx, key, f.launch.TeamRun, mustClaimToken(t, custodyTestIssue, claim.RoleTester))
			if err != nil {
				t.Fatal(err)
			}
			otherWorker, otherProcess := f.processLaunch(other, claim.RoleTester, supervise.StateReady, true)
			if err := f.store.RecordProjectRelease(ctx, run.id, json.RawMessage(`{"sandboxes":[]}`)); err != nil {
				t.Fatal(err)
			}
			if err := f.store.FinishProjectRelease(ctx, run.id, json.RawMessage(`{"sandboxes":[]}`), time.Now()); err != nil {
				t.Fatal(err)
			}
			if _, err := f.store.EndProjectReleasesAtBoot(ctx, f.rig.project, time.Now()); err != nil {
				t.Fatal(err)
			}
			stopped, err := readReleaseStoppedClaims(ctx, f.store, f.rig.project, nil, quietLogger())
			if err != nil {
				t.Fatal(err)
			}
			boot := &workflowRuntime{bootStore: f.store, dispatch: client, projectID: f.rig.project, dispatchProject: "LEGION",
				releaseStopped: stopped, outbox: &outbox{supervisor: f.rig.sup}}
			f.retired.Store(scenario.retired)
			f.joined.Store(scenario.joined)
			snapshot, err := client.WorkflowSnapshot(ctx, custodyTestIssue)
			if err != nil {
				t.Fatal(err)
			}
			f.rig.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
			if err := boot.releaseSelectedTask(ctx, snapshot, snapshot.Tasks[0]); err != nil {
				t.Fatal(err)
			}
			if calls := f.rig.rt.CallsOf("Stop"); len(calls) != 0 {
				t.Fatalf("generic release cleanup reached a project-owned Close: %+v", calls)
			}
			err = boot.resumeProjectTaskReleases(ctx, client, snapshot)
			if scenario.joined {
				if !errors.Is(err, store.ErrTaskCustodyChanged) {
					t.Fatalf("boot recovery did not refuse the unexpected active launch: %v", err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			calls := f.rig.rt.CallsOf("Stop")
			if len(calls) != 1 || !supervise.SameProjectReleaseLocator(&calls[0].Locator, worker.Locator) || f.opened.Load() == scenario.joined {
				t.Fatalf("boot recovery: STOPs %+v, reopened %t, unexpected active launch %t", calls, f.opened.Load(), scenario.joined)
			}
			got, err := f.store.ReadTaskLaunch(ctx, key, f.launch.TeamRun)
			claim, found, claimErr := f.store.ReadClaim(ctx, otherWorker.Token)
			if err != nil || claimErr != nil || !found || got.BindingID != other.BindingID ||
				got.EndedAt != nil || got.ExecutionEndedAt != nil || !supervise.SameProjectReleaseLocator(claim.Locator, &otherProcess) {
				t.Fatalf("recovery changed the joined claim or binding: launch %+v, claim %+v, found %t, errors %v / %v",
					got, claim, found, err, claimErr)
			}
		})
	}
}

type projectReleaseStaleProbe struct {
	runtime.Runtime
	owner runtime.ProjectSandbox
	ended bool
}

func (p *projectReleaseStaleProbe) Probe(ctx context.Context, loc runtime.Locator) (runtime.Observation, error) {
	kind := runtime.Gone
	if target, scoped := runtime.ProjectReleaseWorker(ctx); scoped && !p.ended {
		if target == p.owner {
			kind = runtime.Alive
		} else {
			kind = runtime.Uncertain
		}
	}
	return runtime.Observation{Locator: loc, Kind: kind, At: time.Now()}, nil
}

func TestProjectReleaseOpensOnlyAfterTheOriginalPodProcessEnds(t *testing.T) {
	t.Parallel()
	for _, retired := range []bool{false, true} {
		name := "active binding"
		if retired {
			name = "binding retired after Close"
		}
		t.Run(name, func(t *testing.T) {
			f := newProjectReleaseCustodyFixture(t, false, false)
			c, _ := f.process(supervise.StateLaunching, false)
			ctx := t.Context()
			owner := runtime.ProjectSandbox{Name: "original-sandbox", UID: "original-sandbox-uid", Kind: runtime.ProjectSandboxIssue,
				Issue: c.Issue, Tree: c.Tree, PodUID: "original-pod-uid"}
			loc := runtime.Locator{Runtime: runtime.RuntimeSandbox, Claim: c.Token, Incarnation: runtime.SandboxIncarnation(owner.PodUID, c.Generation),
				Sandbox: &runtime.SandboxLocator{Namespace: "workers", Name: owner.Name, PodUID: owner.PodUID,
					Container: runtime.IssuePodContainer, Generation: c.Generation}}
			if err := f.store.BindTaskProcessAt(ctx, f.launch, loc); err != nil {
				t.Fatal(err)
			}
			before, err := f.store.ReadTaskLaunch(ctx, f.launch.TaskLaunch, f.launch.TeamRun)
			if err != nil || before.EndedAt != nil || !supervise.SameProjectReleaseLocator(before.ProcessLocator, &loc) {
				t.Fatalf("the fixture did not persist its exact running locator: %+v, %v", before, err)
			}
			operation, _, err := f.store.StartProjectRelease(ctx, "LEGION", time.Now, time.Minute)
			if err != nil {
				t.Fatal(err)
			}
			intent := store.ProjectTaskReleaseIntent{Issue: c.Issue, Task: f.launch.Task, TeamRun: f.launch.TeamRun,
				Attempt: f.launch.Attempt, ReleaseID: custodyTestRelease, Pod: owner, Launches: []store.ProjectTaskReleaseLaunch{{
					Attempt: f.launch.Attempt, Number: f.launch.Launch, BindingID: f.launch.BindingID, Claim: c.Token,
					Tree: c.Tree, Generation: c.Generation, Locator: &loc,
				}}}
			if err := f.store.RecordProjectTaskReleaseIntent(ctx, f.rig.project, operation.ID, intent); err != nil {
				t.Fatal(err)
			}
			receipt, err := closeProjectTaskExact(ctx, f.client, intent)
			if err != nil {
				t.Fatal(err)
			}
			f.retired.Store(retired)
			probe := &projectReleaseStaleProbe{Runtime: f.rig.sup.deps.Runtime, owner: owner}
			f.rig.sup.deps.Runtime = probe
			w := &workflowRuntime{bootStore: f.store, outbox: &outbox{supervisor: f.rig.sup}}
			task := closedProjectTask{intent: intent, receipt: receipt}
			err = w.openProjectTask(ctx, f.client, task)
			held, readErr := f.store.ReadTaskLaunch(ctx, f.launch.TaskLaunch, f.launch.TeamRun)
			if !errors.Is(err, store.ErrTaskCustodyChanged) || readErr != nil || held.EndedAt != nil || f.opened.Load() {
				t.Fatalf("a stale cache must preserve the live launch and closed custody: end error %v, durable end %v, Open %t, read error %v",
					err, held.EndedAt, f.opened.Load(), readErr)
			}
			probe.ended = true
			if err := w.openProjectTask(ctx, f.client, task); err != nil {
				t.Fatal(err)
			}
			ended, err := f.store.ReadTaskLaunch(ctx, f.launch.TaskLaunch, f.launch.TeamRun)
			if err != nil || !f.opened.Load() || ended.EndedAt == nil || ended.BindingID != before.BindingID ||
				!supervise.SameProjectReleaseLocator(ended.ProcessLocator, &loc) {
				t.Fatalf("the exact end must reopen custody for the original binding: %+v, Open %t, %v",
					ended, f.opened.Load(), err)
			}
		})
	}
}

type projectReleaseEndProvenanceRuntime struct {
	projectReleaseStaleProbe
	freshReads int
}

func (p *projectReleaseEndProvenanceRuntime) Probe(ctx context.Context, loc runtime.Locator) (runtime.Observation, error) {
	if _, scoped := runtime.ProjectReleaseWorker(ctx); scoped {
		p.freshReads++
	}
	return p.projectReleaseStaleProbe.Probe(ctx, loc)
}

func TestProjectReleaseBootDoesNotOpenOnAnOrdinaryInformerEnd(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"claim marker", "task end copied from claim marker", "predecessor end copied from claim marker",
		"predecessor without a claim", "predecessor without a tree"} {
		t.Run(name, func(t *testing.T) {
			noClaim := name == "predecessor without a claim"
			noTree := name == "predecessor without a tree"
			predecessor := noClaim || noTree || name == "predecessor end copied from claim marker"
			f := newProjectReleaseCustodyFixture(t, false, false)
			c, _ := f.process(supervise.StateLaunching, false)
			ctx := pg.Worker(t.Context(), pg.ClassSupervise)
			owner := runtime.ProjectSandbox{Name: "original-sandbox", UID: "original-sandbox-uid", Kind: runtime.ProjectSandboxIssue,
				Issue: c.Issue, Tree: c.Tree, PodUID: "original-pod-uid"}
			loc := runtime.Locator{Runtime: runtime.RuntimeSandbox, Claim: c.Token, Incarnation: runtime.SandboxIncarnation(owner.PodUID, c.Generation),
				Sandbox: &runtime.SandboxLocator{Namespace: "workers", Name: owner.Name, PodUID: owner.PodUID,
					Container: runtime.IssuePodContainer, Generation: c.Generation}}
			probe := &projectReleaseEndProvenanceRuntime{projectReleaseStaleProbe: projectReleaseStaleProbe{
				Runtime: f.rig.sup.deps.Runtime, owner: owner,
			}}
			f.rig.sup.deps.Runtime = probe
			f.rig.sup.deps.TaskClaim = f.store.HasTaskClaim
			c.Locator, c.State, c.Session = &loc, supervise.StateReady, releaseCustodySession
			if _, err := f.store.PutClaim(ctx, c); err != nil {
				t.Fatal(err)
			}
			if err := f.store.BindTaskProcessAt(ctx, f.launch, loc); err != nil {
				t.Fatal(err)
			}
			if err := f.store.RecordTaskSession(ctx, f.launch, c.Session); err != nil {
				t.Fatal(err)
			}
			machine, _, err := createPinnedForTest(t, f.rig.sup, ctx, c)
			if err != nil {
				t.Fatal(err)
			}
			run, _, err := f.store.StartProjectRelease(ctx, "LEGION", time.Now, time.Minute)
			if err != nil {
				t.Fatal(err)
			}
			snapshot, err := f.client.WorkflowSnapshot(ctx, c.Issue)
			if err != nil {
				t.Fatal(err)
			}
			slot := snapshot.Tasks[0]
			intent := store.ProjectTaskReleaseIntent{Issue: c.Issue, Task: slot.Key, TeamRun: slot.TeamRun, Attempt: slot.Attempt,
				ReleaseID: taskReleaseID("project", run.ID, c.Issue, c.Issue, slot), Pod: owner,
				Launches: []store.ProjectTaskReleaseLaunch{{Attempt: f.launch.Attempt, Number: f.launch.Launch,
					BindingID: f.launch.BindingID, Claim: c.Token, Session: c.Session, Tree: c.Tree,
					Generation: c.Generation, Locator: &loc}}}
			if predecessor {
				if _, err := f.client.CloseTaskRelease(ctx, c.Issue, slot.Key, dispatch.TaskReleaseClose{
					ReleaseID: intent.ReleaseID, TeamRun: slot.TeamRun, Attempt: slot.Attempt,
				}); err != nil {
					t.Fatal(err)
				}
				operation, _, err := f.store.ReadProjectTaskReleaseIntent(ctx, f.rig.project, intent.ReleaseID)
				if err != nil || operation != 0 {
					t.Fatalf("the predecessor Close must have no recorded exact intent: operation %d, %v", operation, err)
				}
			} else {
				if err := f.store.RecordProjectTaskReleaseIntent(ctx, f.rig.project, run.ID, intent); err != nil {
					t.Fatal(err)
				}
				if _, err := closeProjectTaskExact(ctx, f.client, intent); err != nil {
					t.Fatal(err)
				}
			}
			ordinary, err := probe.Probe(ctx, loc)
			if err != nil || ordinary.Kind != runtime.Gone || f.opened.Load() {
				t.Fatalf("ordinary observer fixture did not reach the interrupted Close: %+v, Open %t, %v", ordinary, f.opened.Load(), err)
			}
			if err := machine.Handle(ctx, supervise.RuntimeObservation{Observation: ordinary}); err != nil {
				t.Fatal(err)
			}
			held, found, err := f.store.ReadClaim(ctx, c.Token)
			if err != nil || !found || held.State != supervise.StateQueued || held.ProcessEndedAt().IsZero() ||
				held.ProcessEnded.Generation != c.Generation || held.ProcessEnded.Incarnation != loc.Incarnation ||
				!supervise.SameProjectReleaseLocator(held.Locator, &loc) {
				t.Fatalf("ordinary supervision did not persist the matching original end marker: %+v, found %t, %v", held, found, err)
			}
			saved, err := f.store.ReadTaskLaunch(ctx, f.launch.TaskLaunch, f.launch.TeamRun)
			if err != nil || saved.EndedAt != nil || saved.BindingID != f.launch.BindingID ||
				!supervise.SameProjectReleaseLocator(saved.ProcessLocator, &loc) {
				t.Fatalf("wanted the exact original launch before EndedAt: %+v, %v", saved, err)
			}
			if name != "claim marker" {
				if err := f.store.RecordTaskProcessExit(ctx, saved); err != nil {
					t.Fatal(err)
				}
				saved, err = f.store.ReadTaskLaunch(ctx, f.launch.TaskLaunch, f.launch.TeamRun)
				if err != nil || saved.EndedAt == nil || !saved.EndedAt.Equal(held.ProcessEndedAt()) {
					t.Fatalf("ordinary end recorder did not copy the matching marker: %+v, %v", saved, err)
				}
			}
			fresh, err := probe.projectReleaseStaleProbe.Probe(runtime.WithProjectReleaseWorker(ctx, owner), loc)
			if err != nil || fresh.Kind != runtime.Alive {
				t.Fatalf("the authoritative observation must still see the original launch: %+v, %v", fresh, err)
			}
			if _, err := f.store.EndProjectReleasesAtBoot(ctx, f.rig.project, time.Now()); err != nil {
				t.Fatal(err)
			}
			stopped, err := readReleaseStoppedClaims(ctx, f.store, f.rig.project, nil, quietLogger())
			if err != nil {
				t.Fatal(err)
			}
			w := &workflowRuntime{bootStore: f.store, dispatch: f.client, projectID: f.rig.project, dispatchProject: "LEGION",
				releaseStopped: stopped, outbox: &outbox{supervisor: f.rig.sup}}
			snapshot, err = f.client.WorkflowSnapshot(ctx, c.Issue)
			if err != nil {
				t.Fatal(err)
			}
			if predecessor {
				snapshot.Attempts[0].Launches[0].Session = c.Session
				probe.projectReleaseStaleProbe.owner.UID = ""
			}
			if noClaim || noTree {
				statement := `update claims set tree = '' where token = $1`
				if noClaim {
					statement = `delete from claims where token = $1`
				}
				if changed, err := f.store.Pool().Exec(ctx, statement, c.Token); err != nil || changed.RowsAffected() != 1 {
					t.Fatalf("alter the historical claim without replacing its launch: %v, %v", changed, err)
				}
				stored, found, err := f.store.ReadClaim(ctx, c.Token)
				if err != nil || found != noTree || stored.Tree != "" {
					t.Fatalf("wanted absent claim or empty historical tree, got claim %v tree %q: %v", found, stored.Tree, err)
				}
				probe.projectReleaseStaleProbe.owner.Tree = ""
			}
			err = w.resumeProjectTaskReleases(ctx, f.client, snapshot)
			if f.opened.Load() {
				t.Fatalf("boot sent Open for the live original binding %s after an ordinary false end: fresh probes %d, STOP calls %d, replay error %v",
					saved.BindingID, probe.freshReads, len(f.rig.rt.CallsOf("Stop")), err)
			}
			if len(f.rig.rt.CallsOf("Stop")) != 0 {
				t.Fatalf("boot reached a launcher in a quarantined false-end case: %+v", f.rig.rt.CallsOf("Stop"))
			}
			if probe.freshReads != 1 {
				t.Fatalf("boot read the original process %d times while it still ran, want one scoped observation", probe.freshReads)
			}
			if predecessor {
				if err != nil {
					t.Fatalf("boot could not continue with the predecessor grant held: %v", err)
				}
				probe.ended = true
				if err := w.resumeProjectTaskReleases(ctx, f.client, snapshot); err != nil || !f.opened.Load() ||
					probe.freshReads != 2 || len(f.rig.rt.CallsOf("Stop")) != 0 {
					t.Fatalf("fresh predecessor exit: Open %t, reads %d, STOP calls %d, error %v",
						f.opened.Load(), probe.freshReads, len(f.rig.rt.CallsOf("Stop")), err)
				}
				after, err := f.store.ReadTaskLaunch(ctx, saved.TaskLaunch, saved.TeamRun)
				if err != nil || after.BindingID != saved.BindingID || after.Session != saved.Session ||
					after.ProcessGeneration != saved.ProcessGeneration || after.EndedAt == nil ||
					!after.EndedAt.Equal(*saved.EndedAt) || !supervise.SameProjectReleaseLocator(after.ProcessLocator, saved.ProcessLocator) {
					t.Fatalf("proving an old exit changed the original saved launch: %+v, %v", after, err)
				}
			}
		})
	}
}
