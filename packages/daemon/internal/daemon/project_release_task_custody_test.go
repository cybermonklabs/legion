package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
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
	t        *testing.T
	store    *store.Store
	rig      *issueRig
	pods     *releasePods
	launch   store.SavedTaskLaunch
	client   *dispatch.HTTPClient
	handler  http.Handler
	releaser *projectReleaser
	closed   atomic.Bool
	opened   atomic.Bool
	closeID  atomic.Pointer[string]
	closeAt  time.Time
	outage   bool
}

func newProjectReleaseCustodyFixture(t *testing.T, withPod, outage bool) *projectReleaseCustodyFixture {
	t.Helper()
	st := taskCustodyTestStore(t)
	rig := newIssueRig(t)
	rig.sup.store, rig.sup.deps.Store = st, st
	take, err := st.ReserveTaskTake(t.Context(), custodyTestIssue, "build", 5)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskTake(t.Context(), take, custodyTestAttempt); err != nil {
		t.Fatal(err)
	}
	worker := mustClaimToken(t, custodyTestIssue, claim.RoleImplementer)
	key := claim.TaskLaunch{Issue: custodyTestIssue, Task: "build", Attempt: custodyTestAttempt, Launch: 1}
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
	fixture.releaser = releaser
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
	var answer any
	switch r.Method + " " + r.URL.Path {
	case "GET " + issuePath + "/workflow":
		if f.outage {
			http.Error(w, "the task custody service is unavailable", http.StatusServiceUnavailable)
			return
		}
		slot := dispatch.WorkflowTaskSlot{Key: "build", TeamRun: f.launch.TeamRun, Attempt: custodyTestAttempt}
		if id := f.closeID.Load(); id != nil && !f.opened.Load() {
			slot.ClosedAt, slot.ReleaseID = &f.closeAt, *id
		}
		answer = dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true,
			Tasks: []dispatch.WorkflowTaskSlot{slot, {Key: "outside", TeamRun: "another-team", Attempt: "another-attempt"}}}
	case "POST " + issuePath + "/tasks/build/release/close":
		var closeBody dispatch.TaskReleaseClose
		if err := json.NewDecoder(r.Body).Decode(&closeBody); err != nil || closeBody.TeamRun != f.launch.TeamRun ||
			closeBody.Attempt != custodyTestAttempt || closeBody.ReleaseID == "" {
			f.t.Errorf("close custody = %+v, %v", closeBody, err)
			w.WriteHeader(http.StatusConflict)
			return
		}
		f.pods.mu.Lock()
		deleted := len(f.pods.deleted)
		f.pods.mu.Unlock()
		if deleted != 0 {
			f.t.Error("the pod was deleted before its task closed")
		}
		f.closed.Store(true)
		f.closeID.CompareAndSwap(nil, &closeBody.ReleaseID)
		answer = dispatch.TaskRelease{Task: "build", ReleaseID: *f.closeID.Load(), ClosedAt: &f.closeAt,
			Launches: []dispatch.TaskLaunchEnd{{Attempt: custodyTestAttempt, Number: 1}}}
	case "POST " + issuePath + "/tasks/build/release/open":
		var open dispatch.TaskReleaseOpen
		wantEnded := []dispatch.TaskLaunchEnd{{Attempt: custodyTestAttempt, Number: 1, BindingID: f.launch.BindingID}}
		id := f.closeID.Load()
		if err := json.NewDecoder(r.Body).Decode(&open); err != nil || id == nil || open.TeamRun != f.launch.TeamRun ||
			open.ReleaseID != *id || !slices.Equal(open.Ended, wantEnded) {
			f.t.Errorf("open custody = %+v, %v, without its exact close and launch", open, err)
			w.WriteHeader(http.StatusConflict)
			return
		}
		launch, found, err := f.store.LatestTaskLaunch(r.Context(), custodyTestIssue, "build", custodyTestAttempt)
		if err != nil || !found || launch.EndedAt == nil || launch.BindingID != f.launch.BindingID {
			f.t.Errorf("open before exact task end was durable: %+v, found %t, %v", launch, found, err)
			w.WriteHeader(http.StatusConflict)
			return
		}
		if f.opened.Swap(true) {
			f.t.Error("opened the same project release twice")
		}
		answer = dispatch.TaskRelease{Task: "build", ReleaseID: *id}
	case "PUT " + issuePath + "/runs/" + custodyTestAttempt + "/launches/1/execution":
		var execution report.LaunchExecution
		if err := json.NewDecoder(r.Body).Decode(&execution); err != nil || f.opened.Load() || execution.TeamRun != f.launch.TeamRun ||
			execution.BindingID != f.launch.BindingID || execution.EndedAt == nil {
			f.t.Errorf("launch end = %+v, %v, want the exact end before the open", execution, err)
			w.WriteHeader(http.StatusConflict)
			return
		}
		answer = struct{}{}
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
	f.t.Helper()
	ctx := f.t.Context()
	_, err := f.store.OpenTreeLifecycle(ctx, f.rig.project, custodyTestIssue, treelifecycle.AuthorityWorkflow)
	if err != nil {
		f.t.Fatal(err)
	}
	const boot = "project-release-worker-boot"
	c := supervise.Claim{Token: f.launch.Claim, Project: f.rig.project, Tree: custodyTestIssue,
		Issue: custodyTestIssue, Role: claim.RoleImplementer, State: state, Generation: 1, BootTokenHash: supervise.HashBootToken(boot)}
	loc, err := f.rig.rt.Spawn(ctx, runtime.SpawnSpec{Claim: c.Token, Project: c.Project, Tree: c.Tree, Issue: c.Issue,
		Role: c.Role, Generation: c.Generation, BootToken: boot})
	if err != nil {
		f.t.Fatal(err)
	}
	if saveLocator {
		c.Locator, c.Session = &loc, releaseCustodySession
	}
	if _, err := f.store.PutClaim(ctx, c); err != nil {
		f.t.Fatal(err)
	}
	if err := f.store.BindTaskProcess(ctx, f.launch, c.Generation); err != nil {
		f.t.Fatal(err)
	}
	if saveLocator {
		if err := f.store.RecordTaskSession(ctx, f.launch, c.Session); err != nil {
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
		name string
		own  bool
	}{
		{name: "the interrupted project release", own: true},
		{name: "a separate task stop"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newProjectReleaseCustodyFixture(t, false, false)
			f.process(supervise.StateReady, true)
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
			if _, err := f.client.CloseTaskRelease(ctx, custodyTestIssue, slot.Key, dispatch.TaskReleaseClose{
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
			if f.opened.Load() != tc.own {
				t.Fatalf("the recorded project operation opened custody = %t, want %t", f.opened.Load(), tc.own)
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
	err := w.openTaskGrant(t.Context(), f.client, custodyTestIssue, f.launch.TeamRun, closed, true)
	if !errors.Is(err, store.ErrTaskCustodyChanged) || f.opened.Load() {
		t.Fatalf("release without a durable local row returned %v and opened = %t", err, f.opened.Load())
	}
}

type scopeReceiptRuntime struct {
	*fake.Runtime
	receipt atomic.Pointer[runtime.Locator]
}

func (r *scopeReceiptRuntime) ExecutionScopeEnd(_ context.Context, loc runtime.Locator, generation uint64) (runtime.ExecutionScopeEndKind, error) {
	if generation == 1 && reflect.DeepEqual(r.receipt.Load(), &loc) {
		return runtime.ScopeEnded, nil
	}
	return "", nil
}

type lateReleasePods struct {
	*releasePods
	beforeSuspend func(context.Context) error
}

func (p lateReleasePods) ProjectSandboxes(context.Context) ([]runtime.ProjectSandbox, error) {
	return nil, nil
}

func (p lateReleasePods) SuspendIssue(ctx context.Context, issue, tree string, authorize func(context.Context) (bool, error),
	settle ...func(context.Context, runtime.ActRead) error) error {
	if p.beforeSuspend != nil {
		if err := p.beforeSuspend(ctx); err != nil {
			return err
		}
	}
	return p.releasePods.SuspendIssue(ctx, issue, tree, authorize, settle...)
}

func TestProjectReleaseKeepsARefusedScopeAcrossTheSecondListAndBoot(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"stored", "supervised"} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			f := newProjectReleaseCustodyFixture(t, true, false)
			f.releaser.pods = lateReleasePods{releasePods: f.pods}
			f.releaser.defaultBound, f.releaser.stopTimeout = time.Millisecond, time.Millisecond
			rt := &scopeReceiptRuntime{Runtime: f.rig.rt}
			f.rig.sup.deps.Runtime = rt
			c := supervise.Claim{Token: f.launch.Claim, Project: f.rig.project, Issue: custodyTestIssue, Tree: custodyTestIssue,
				Role: claim.RoleImplementer, State: supervise.StateFailed, Generation: 2, LastStartRow: 41,
				FailedAt: time.Now().UTC().Truncate(time.Microsecond)}
			if _, err := f.store.PutClaim(ctx, c); err != nil {
				t.Fatal(err)
			}
			loc := podUpdateLocator(c.Token, c.Issue, "uid-release-pod")
			if err := f.store.RequestExecutionScopeStop(ctx, runtime.ExecutionScope{
				Project: c.Project, Issue: c.Issue, Tree: c.Tree, Claim: c.Token, Generation: 1, Locator: loc,
			}); err != nil {
				t.Fatal(err)
			}
			if _, err := f.store.Pool().Exec(ctx, `update claims set infrastructure_failure = $2::jsonb where token = $1`, c.Token,
				map[string]any{"id": "refused", "stage": "stop", "boundary": "kubernetes", "class": "permanent", "code": "Forbidden", "cause": "stop_refused", "at": c.FailedAt}); err != nil {
				t.Fatal(err)
			}
			if name == "supervised" {
				_, unpin, found, err := f.rig.sup.MachineOf(ctx, c.Token)
				if err != nil || !found {
					t.Fatalf("load failed claim = %v, %v", found, err)
				}
				defer unpin()
			}
			rt.receipt.Store(podUpdateLocator(c.Token, c.Issue, podUpdateReplacementPod))
			f.start()
			result := f.result()
			if len(result.Result.Sandboxes) != 1 || result.Result.Sandboxes[0].Outcome != api.ReleaseLeft ||
				len(f.pods.deleted) != 0 || !f.closed.Load() || f.opened.Load() {
				t.Fatalf("after the late list, result = %+v, deleted %v, closed %t, opened %t", result.Result, f.pods.deleted, f.closed.Load(), f.opened.Load())
			}
			snapshot, err := f.client.WorkflowSnapshot(ctx, custodyTestIssue)
			if err != nil {
				t.Fatal(err)
			}
			boot := &workflowRuntime{bootStore: f.store, dispatch: f.client, projectID: f.rig.project,
				outbox: &outbox{supervisor: f.rig.sup}, releaseStopped: &releaseStoppedClaims{projectReleaseIDs: []int64{result.ID}}}
			if err := boot.resumeProjectTaskReleases(ctx, f.client, snapshot); err == nil || f.opened.Load() {
				t.Fatalf("boot with a receipt for a different pod = %v, opened %t", err, f.opened.Load())
			}
			rt.receipt.Store(loc)
			if err := boot.resumeProjectTaskReleases(ctx, f.client, snapshot); err != nil || !f.opened.Load() {
				t.Fatalf("boot with the exact receipt = %v, opened %t", err, f.opened.Load())
			}
			if pending, err := f.store.UnresolvedClaimScopes(ctx, c.Token); err != nil || len(pending) != 0 {
				t.Fatalf("the exact receipt left %+v, %v", pending, err)
			}
		})
	}
}

func TestProjectReleaseRechecksScopesUnderThePodLaunchTurn(t *testing.T) {
	t.Parallel()
	f := newProjectReleaseCustodyFixture(t, true, false)
	var entered atomic.Bool
	f.releaser.pods = lateReleasePods{releasePods: f.pods, beforeSuspend: func(ctx context.Context) error {
		entered.Store(true)
		return f.store.RequestExecutionScopeStop(ctx, runtime.ExecutionScope{Project: f.rig.project, Issue: custodyTestIssue,
			Tree: custodyTestIssue, Claim: f.launch.Claim, Generation: 1})
	}}
	f.start()
	result := f.result().Result
	if !entered.Load() || len(result.Sandboxes) != 1 || result.Sandboxes[0].Outcome != api.ReleaseLeft || len(f.pods.deleted) != 0 {
		t.Fatalf("late stop during suspension = %+v, deleted %v", result, f.pods.deleted)
	}
}
