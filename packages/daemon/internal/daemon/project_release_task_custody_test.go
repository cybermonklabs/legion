package daemon

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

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
	t       *testing.T
	store   *store.Store
	rig     *issueRig
	pods    *releasePods
	launch  store.SavedTaskLaunch
	client  *dispatch.HTTPClient
	handler http.Handler
	closed  atomic.Bool
	opened  atomic.Bool
	outage  bool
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
	fixture := &projectReleaseCustodyFixture{t: t, store: st, rig: rig, pods: pods, launch: launch, outage: outage}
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
	var answer any
	switch r.Method + " " + r.URL.Path {
	case "GET " + issuePath + "/workflow":
		if f.outage {
			http.Error(w, "the task custody service is unavailable", http.StatusServiceUnavailable)
			return
		}
		answer = dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true,
			Tasks: []dispatch.WorkflowTaskSlot{
				{Key: "build", TeamRun: f.launch.TeamRun, Attempt: custodyTestAttempt},
				{Key: "outside", TeamRun: "another-team", Attempt: "another-attempt"},
			}}
	case "POST " + issuePath + "/tasks/build/release/close":
		var closeBody dispatch.TaskReleaseClose
		if err := json.NewDecoder(r.Body).Decode(&closeBody); err != nil ||
			closeBody != (dispatch.TaskReleaseClose{TeamRun: f.launch.TeamRun, Attempt: custodyTestAttempt}) {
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
		at := time.Now()
		answer = dispatch.TaskRelease{Task: "build", ReleaseID: custodyTestRelease, ClosedAt: &at,
			Launches: []dispatch.TaskLaunchEnd{{Attempt: custodyTestAttempt, Number: 1}}}
	case "POST " + issuePath + "/tasks/build/release/open":
		var open dispatch.TaskReleaseOpen
		wantEnded := []dispatch.TaskLaunchEnd{{Attempt: custodyTestAttempt, Number: 1}}
		if err := json.NewDecoder(r.Body).Decode(&open); err != nil || !f.closed.Load() || open.TeamRun != f.launch.TeamRun ||
			open.ReleaseID != custodyTestRelease || !slices.Equal(open.Ended, wantEnded) {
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
		answer = dispatch.TaskRelease{Task: "build", ReleaseID: custodyTestRelease}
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
	life, err := f.store.OpenTreeLifecycle(ctx, f.rig.project, custodyTestIssue, treelifecycle.AuthorityWorkflow)
	if err != nil {
		f.t.Fatal(err)
	}
	const boot = "project-release-worker-boot"
	c := supervise.Claim{Token: f.launch.Claim, Project: f.rig.project, Tree: custodyTestIssue, TreeEpoch: life.Epoch,
		Issue: custodyTestIssue, Role: claim.RoleImplementer, State: state, Generation: 1, BootTokenHash: supervise.HashBootToken(boot)}
	loc, err := f.rig.rt.Spawn(ctx, runtime.SpawnSpec{Claim: c.Token, Project: c.Project, Tree: c.Tree, Issue: c.Issue,
		Role: c.Role, Generation: c.Generation, BootToken: boot})
	if err != nil {
		f.t.Fatal(err)
	}
	if saveLocator {
		c.Locator, c.Session = &loc, releaseCustodySession
	}
	if err := f.store.PutClaim(ctx, c); err != nil {
		f.t.Fatal(err)
	}
	if err := f.store.BindTaskProcess(ctx, f.launch, c.Generation); err != nil {
		f.t.Fatal(err)
	}
	if saveLocator {
		if err := f.store.RecordTaskSession(ctx, f.launch, c.Session); err != nil {
			f.t.Fatal(err)
		}
		if _, _, err := createPinnedForTest(f.t, f.rig.sup, ctx, c, ""); err != nil {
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
	f.rig.rt.HoldSuspend(func(loc runtime.Locator) {
		firstStop.Do(func() {
			entered <- loc
			<-unblock
		})
	})
	f.rig.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
	f.start()
	loc := testwait.ReceiveWithin(t, 5*time.Second, "the old launch reaching suspend", "the test holds the old process here", entered)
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
	if !slices.Equal(f.pods.deleted, []string{"issue-pod"}) {
		t.Errorf("deleted Sandboxes = %v, want the issue pod exactly once", f.pods.deleted)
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
	if len(f.pods.deleted) != 0 || len(f.rig.rt.CallsOf("Suspend")) != 0 || f.closed.Load() || f.opened.Load() {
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
