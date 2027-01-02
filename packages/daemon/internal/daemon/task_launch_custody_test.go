package daemon

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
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

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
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

func TestFormerTaskUsesItsStoredScopeEndAfterTheAgentRunsAnotherGeneration(t *testing.T) {
	t.Parallel()
	const role = claim.RoleImplementer
	rig := newPodUpdateRig(t)
	ctx := rig.ctx
	const issue = podUpdateIssue
	token := mustClaimToken(t, issue, role)
	process := podUpdateLocator(token, issue, podUpdatePod)
	process.Sandbox.Name = issueSandboxNamed(t, issue)
	c := supervise.Claim{Token: token, Project: podUpdateProject, Issue: issue, Tree: issue, Role: role,
		Generation: 1, State: supervise.StateReady, Session: "reuse-session", Locator: process}
	if _, err := rig.st.AdmitClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	launch := recordsLaunchersTask(t, rig.st, c, c.Issue)
	if launch.ProcessLocator == nil {
		t.Fatal("the first task has no pod locator")
	}
	loc := launch.ProcessLocator
	pod, name := loc.Sandbox.PodUID, loc.Sandbox.Name
	const sandboxUID, launcherKey = "reuse-sandbox", "reuse-fixture"
	object := startupSandbox(name, c.Issue, sandboxUID, 1)
	template := object["spec"].(map[string]any)["podTemplate"].(map[string]any)["spec"].(map[string]any)
	template["containers"].([]any)[0].(map[string]any)["command"] = []string{"legion", "launcher", "--role", string(role)}
	cluster := scopedReviewPodAPI(t, object, pod, podUpdateRepo)
	secret := name + "-" + string(role) + "-boot"
	cluster.putLocked("secrets", secret, map[string]any{
		"apiVersion": "v1", "kind": "Secret",
		"metadata": map[string]any{"name": secret, "namespace": loc.Sandbox.Namespace,
			"annotations":     map[string]any{"legion.dev/issue": c.Issue, "legion.dev/launcher-pod-uid": pod},
			"ownerReferences": []any{map[string]any{"apiVersion": "agents.x-k8s.io/v1beta1", "kind": "Sandbox", "name": name, "uid": sandboxUID}}},
		"data": map[string]any{"LAUNCHER_TOKEN": []byte(launcherKey)},
	})
	rt := issueSandboxRuntime(t, cluster, rig.st)
	rig.sup.deps.Runtime = rt
	handler, _, declined := rt.LauncherResolver()(shimwire.LauncherHello{
		Role: string(role), Sandbox: name, PodUID: pod, LauncherID: "reuse-launcher", Token: launcherKey,
	})
	if declined != "" {
		t.Fatal(declined)
	}
	server, peer := net.Pipe()
	t.Cleanup(func() { _ = server.Close(); _ = peer.Close() })
	go handler.ServeLauncher(server, bufio.NewReader(server), shimwire.NewWriter(server))
	writer := shimwire.NewWriter(peer)
	if err := writer.WriteFrame(shimwire.LauncherState{
		LastExit: &shimwire.LauncherExit{Generation: c.Generation, ScopeEnded: true},
	}); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the first generation's drain", func() bool {
		ended, err := rt.TaskScopeEnd(ctx, *loc, c.Generation)
		return err == nil && ended
	})
	if err := rig.st.RecordTaskScopeEnd(ctx, launch, runtime.Observation{Locator: *loc, Kind: runtime.Gone, At: rig.clock.Now()}); err != nil {
		t.Fatal(err)
	}
	nextLoc := podUpdateLocator(token, issue, pod)
	nextLoc.Sandbox.Name = name
	nextLoc.Sandbox.Generation = 2
	nextLoc.Incarnation = runtime.SandboxIncarnation(pod, 2)
	if _, err := rig.st.Pool().Exec(ctx, `update claims set generation = $2, locator = $3 where token = $1`,
		c.Token, nextLoc.Sandbox.Generation, nextLoc); err != nil {
		t.Fatal(err)
	}
	if err := writer.WriteFrame(shimwire.LauncherState{
		Child:    &shimwire.LauncherChild{Generation: nextLoc.Sandbox.Generation, PID: 42},
		LastExit: &shimwire.LauncherExit{Generation: c.Generation, ScopeEnded: true},
	}); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the next generation's launcher state", func() bool {
		obs, err := rt.Probe(ctx, *nextLoc)
		return err == nil && obs.Kind == runtime.Alive
	})
	if err := writer.WriteFrame(shimwire.LauncherState{
		LastExit: &shimwire.LauncherExit{Generation: nextLoc.Sandbox.Generation, ScopeEnded: true},
	}); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the second generation's drain replaced the first exit", func() bool {
		ended, err := rt.TaskScopeEnd(ctx, *nextLoc, nextLoc.Sandbox.Generation)
		return err == nil && ended
	})
	work := &workflowRuntime{bootStore: rig.st, outbox: rig.lane}
	snapshot := dispatch.WorkflowSnapshot{Issue: c.Issue}
	successor := mustClaimToken(t, c.Issue, claim.RoleReviewer)
	if free, err := work.endFormerTaskAgents(ctx, snapshot, launch.Task, successor); !free || err != nil {
		t.Fatalf("the successor cannot take the first task after its stored end: free=%t, error=%v", free, err)
	}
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

func TestATaskClaimOfATreeMemberRunsInItsRootsTree(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		memberTree bool
	}{
		{name: "a new claim"},
		{name: "a claim admitted in the member's own tree", memberTree: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			const root = "LEGION-208"
			st := openOutboxStore(t, isolatedOutboxPool(t))
			if _, err := st.Pool().Exec(ctx, `insert into issues (key, tree, parent, project, title, phase, generation, status, rank, last_dispatch_seq)
				values ($1, $1, null, 'LEGION', 'The root', 'implementing', 1, 'in_progress', 'A', 1),
				       ($2, $1, $1, 'LEGION', 'The member', 'admitted', 1, 'in_progress', 'B', 1)`, root, custodyTestIssue); err != nil {
				t.Fatal(err)
			}
			r := newIssueRig(t)
			r.sup.store, r.sup.deps.Store = st, st
			take, err := st.ReserveTaskTake(ctx, custodyTestIssue, "build", 5)
			if err != nil {
				t.Fatal(err)
			}
			if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
				t.Fatal(err)
			}
			w := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: &taskConfirmationTestClient{team: take.TeamRun},
				dispatchProject: "LEGION", projectID: "legion", outbox: &outbox{supervisor: r.sup}}
			snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true,
				Attempts: []dispatch.WorkflowAttempt{{ID: custodyTestAttempt, TaskKey: "build", TeamRun: take.TeamRun,
					Definition: dispatch.WorkflowTask{ID: "build", Role: "planner"}}}}
			if tc.memberTree {
				worker, err := claim.AgentToken("legion", custodyTestIssue, claim.Agent(taskSlotName(taskAgentKey(snapshot, snapshot.Attempts[0]))))
				if err != nil {
					t.Fatal(err)
				}
				if err := st.AdmitTaskClaim(ctx, supervise.Claim{Token: worker, Project: "legion", Issue: custodyTestIssue, Tree: custodyTestIssue,
					Role: claim.RolePlanner, State: supervise.StateQueued}); err != nil {
					t.Fatal(err)
				}
			}
			slot := dispatch.WorkflowTaskSlot{Key: "build", TeamRun: take.TeamRun, Attempt: custodyTestAttempt, LaunchReady: true, ReadinessRevision: 6}
			if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil {
				t.Fatal(err)
			}
			saved, found, err := st.LatestTaskLaunch(ctx, custodyTestIssue, "build", custodyTestAttempt)
			if err != nil || !found {
				t.Fatalf("the task launch of %s = %+v, %t, %v, want its reservation", custodyTestIssue, saved, found, err)
			}
			admitted, found, err := st.ClaimOfProject(ctx, "legion", saved.Claim)
			if err != nil || !found || admitted.Issue != custodyTestIssue || admitted.Tree != root {
				t.Fatalf("the task claim %s of %s, a member of tree %s, is %+v (found %t, %v), want it in tree %s, where the member's architect runs",
					saved.Claim, custodyTestIssue, root, admitted, found, err, root)
			}
		})
	}
}

func TestTaskReleaseClosesBeforeStopAndOpensOnlyAfterDurableEnd(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, status string
		open         bool
		role         claim.Role
	}{
		{name: "stopped issue", status: "backlog", open: true, role: claim.RoleImplementer},
		{name: "backlog stops the planner", status: "backlog", open: true, role: claim.RolePlanner},
		{name: "normally closed issue", status: "done", role: claim.RoleImplementer},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checkTaskReleaseBeforeIssueSuspension(t, tc.status, tc.open, tc.role)
		})
	}
}

func checkTaskReleaseBeforeIssueSuspension(t *testing.T, status string, open bool, role claim.Role) {
	t.Helper()
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	r := newIssueRig(t)
	r.sup.store, r.sup.deps.Store = st, st
	rt := &taskReleaseProbeRuntime{Runtime: r.rt}
	r.sup.deps.Runtime = rt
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
			Definition: dispatch.WorkflowTask{ID: "build", Role: string(role)},
			Launches:   []dispatch.WorkflowLaunch{{Number: 1}}, StartedAt: new(time.Unix(0, 0))}}}
	slot := dispatch.WorkflowTaskSlot{Key: "build", TeamRun: take.TeamRun, Attempt: custodyTestAttempt, LaunchReady: true, ReadinessRevision: 6}
	if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil {
		t.Fatal(err)
	}
	initial, found, err := st.LatestTaskLaunch(ctx, snapshot.Issue, slot.Key, slot.Attempt)
	if err != nil || !found || initial.ProcessGeneration == 0 || initial.ProcessLocator == nil {
		t.Fatalf("initial exact launch = %+v, found %t, %v", initial, found, err)
	}
	machine, unpin, found, err := r.sup.MachineOf(ctx, initial.Claim)
	if err != nil || !found {
		t.Fatalf("launched worker claim found %t, %v", found, err)
	}
	defer unpin()
	r.conns.Register(initial.Claim, fake.NewConn())
	r.sayReady(initial.Claim, machine)
	if !open {
		attempt := &snapshot.Attempts[0]
		attempt.Current, attempt.PassStands = true, true
		attempt.Report = &report.Receipt{ID: "completed-task-report", Issue: snapshot.Issue, Run: attempt.ID,
			Launch: initial.Launch, Session: machine.Claim().Session, Status: report.Accepted}
	}
	if _, err := st.Pool().Exec(ctx, `update issues set phase = 'done', status = $2, linger_until = now() + interval '1 hour'
		where key = $1`, snapshot.Issue, status); err != nil {
		t.Fatal(err)
	}
	snapshot.Status, snapshot.Open = status, open
	snapshot.Tasks = []dispatch.WorkflowTaskSlot{slot}
	closing := store.IssueClose{Issue: snapshot.Issue, Tree: snapshot.Issue, IssueGeneration: 1, TreeGeneration: 1, Row: 10}
	checkSuspension := func(t *testing.T, wantWait string) {
		t.Helper()
		act, err := st.IssueSuspension(t.Context(), r.project, closing, record.OutOfWorkflow)
		if wantWait == "" {
			if err != nil || !act {
				t.Fatalf("suspension = %t, %v; want authorization", act, err)
			}
		} else if act || !errors.Is(err, wait.ErrWaiting) || !strings.HasSuffix(err.Error(), wantWait) {
			t.Fatalf("suspension = %t, %v; want a wait ending with %q", act, err, wantWait)
		}
	}
	const running, unknown = "process recorded as running", "process liveness unknown"
	var beforeStop runtime.Observation
	t.Run("running process", func(t *testing.T) {
		o, err := r.rt.Probe(t.Context(), *initial.ProcessLocator)
		if err != nil || o.Kind != runtime.Alive {
			t.Fatalf("live launch probe = %v, %v; want alive", o.Kind, err)
		}
		beforeStop = o
		checkSuspension(t, running)
	})
	scriptUncertain := sync.OnceFunc(func() {
		r.rt.ScriptProbeOf(initial.Claim, fake.ProbeResult{Kind: runtime.Uncertain})
	})
	r.rt.HoldStop(func(loc runtime.Locator) {
		if client.closed == nil || loc.Claim != initial.Claim || loc.Incarnation != initial.ProcessLocator.Incarnation {
			t.Errorf("stop = %s at %q, closed %t, want %s at %q after closing custody",
				loc.Claim, loc.Incarnation, client.closed != nil, initial.Claim, initial.ProcessLocator.Incarnation)
		}
		scriptUncertain()
	})
	probesBeforeRelease := len(r.rt.CallsOf("Probe"))
	if err := w.applyTaskSnapshot(ctx, snapshot, nil, nil); err == nil || client.opened || client.closed == nil {
		t.Fatalf("release while the process end is unknown = %v, closed %v, opened %v", err, client.closed != nil, client.opened)
	}
	if stopped := r.rt.CallsOf("Stop"); len(stopped) != 1 {
		t.Fatalf("release made %d stop requests, want one before the uncertain probe", len(stopped))
	}
	probes := r.rt.CallsOf("Probe")[probesBeforeRelease:]
	if len(probes) != 1 || !reflect.DeepEqual(&probes[0].Locator, initial.ProcessLocator) {
		t.Fatalf("release probes after the unproved Stop = %+v, want one for %+v", probes, initial.ProcessLocator)
	}
	scope, found, err := st.ReadExecutionScope(ctx, initial.Claim, initial.ProcessGeneration)
	if err != nil || !found || scope.StopRequestedAt.IsZero() || !scope.EndedAt.IsZero() ||
		!reflect.DeepEqual(scope.Locator, initial.ProcessLocator) {
		t.Fatalf("release lost the exact pending Stop before proof: %+v, found %t, %v", scope, found, err)
	}
	t.Run("unknown process liveness after stop", func(t *testing.T) {
		c, found, err := st.ReadClaim(t.Context(), initial.Claim)
		if err != nil || !found || !c.ProcessEndedAt().IsZero() || c.UncertainStreak != 1 {
			t.Errorf("claim after one uncertain probe: streak %d, end %v, found %t, error %v; want streak 1 and no recorded end",
				c.UncertainStreak, c.ProcessEndedAt(), found, err)
		}
		checkSuspension(t, unknown)
	})
	t.Run("late alive observation cannot clear the unanswered probe", func(t *testing.T) {
		r.rt.HoldProbe(func(runtime.Locator) { r.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Uncertain}) })
		t.Cleanup(func() { r.rt.HoldProbe(nil) })
		if err := machine.Handle(t.Context(), supervise.RuntimeObservation{Observation: beforeStop}); err != nil {
			t.Fatal(err)
		}
		c, found, err := st.ReadClaim(t.Context(), initial.Claim)
		if err != nil || !found || c.UncertainStreak != 2 {
			t.Errorf("claim after a second unanswered probe: streak %d, found %t, error %v; want streak 2", c.UncertainStreak, found, err)
		}
		checkSuspension(t, unknown)
	})
	t.Run("alive probe for another incarnation leaves uncertainty", func(t *testing.T) {
		other := *initial.ProcessLocator
		other.Incarnation += "-old"
		rt.aliveLocator.Store(&other)
		r.rt.HoldProbe(func(runtime.Locator) { r.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Alive}) })
		t.Cleanup(func() {
			rt.aliveLocator.Store(nil)
			r.rt.HoldProbe(nil)
		})
		probes := len(r.rt.CallsOf("Probe"))
		if err := machine.Handle(t.Context(), supervise.RuntimeObservation{Observation: beforeStop}); err != nil {
			t.Fatal(err)
		}
		if got := len(r.rt.CallsOf("Probe")) - probes; got != 1 {
			t.Errorf("recheck made %d probes, want one", got)
		}
		c, found, err := st.ReadClaim(t.Context(), initial.Claim)
		if err != nil || !found || c.UncertainStreak != 2 {
			t.Errorf("claim after another incarnation answered alive: streak %d, found %t, error %v; want streak 2", c.UncertainStreak, found, err)
		}
		checkSuspension(t, unknown)
	})
	t.Run("fresh alive probe clears uncertainty", func(t *testing.T) {
		r.rt.HoldProbe(func(runtime.Locator) { r.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Alive}) })
		t.Cleanup(func() { r.rt.HoldProbe(nil) })
		if err := machine.Handle(t.Context(), supervise.RuntimeObservation{Observation: beforeStop}); err != nil {
			t.Fatal(err)
		}
		c, found, err := st.ReadClaim(t.Context(), initial.Claim)
		if err != nil || !found || c.UncertainStreak != 0 {
			t.Errorf("claim after a fresh live check: streak %d, found %t, error %v; want streak 0", c.UncertainStreak, found, err)
		}
		checkSuspension(t, running)
	})
	scope, found, err = st.ReadExecutionScope(ctx, initial.Claim, initial.ProcessGeneration)
	if err != nil || !found || scope.StopRequestedAt.IsZero() || !scope.EndedAt.IsZero() {
		t.Fatalf("the liveness checks must leave the exact scope Stop pending: %+v, found %t, %v", scope, found, err)
	}
	slot.ClosedAt, slot.ReleaseID = client.closed, custodyTestRelease
	snapshot.Tasks[0] = slot
	if waiting, err := w.closedTaskGrantWait(ctx, snapshot, slot); err != nil || waiting == "" {
		t.Fatalf("an uncertain process end let the issue resume: waiting %q, %v", waiting, err)
	}
	// The agent's session recorded its end; the outbox has not delivered it to Dispatch yet.
	if _, err := st.Pool().Exec(ctx, `update task_agent_launches set execution_ended_at = date_trunc('milliseconds', now()),
		execution_model = 'model-of-the-stopped-launch' where binding_id = $1`, initial.BindingID); err != nil {
		t.Fatal(err)
	}
	rt.scopeProved.Store(true)
	w = &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: "legion", outbox: &outbox{supervisor: r.sup}}
	if err := w.applyTaskSnapshot(ctx, snapshot, nil, nil); err != nil {
		t.Fatalf("observe the stopped process after restart: %v", err)
	}
	launch, found, err := st.LatestTaskLaunch(ctx, snapshot.Issue, slot.Key, slot.Attempt)
	if err != nil || !found || launch.TaskLaunch != initial.TaskLaunch || launch.BindingID != initial.BindingID ||
		launch.ProcessGeneration != initial.ProcessGeneration || launch.EndedAt == nil {
		t.Fatalf("the closed task's exact launch did not record its observed process end: %+v, found %t, %v", launch, found, err)
	}
	if waiting, err := w.closedTaskGrantWait(ctx, snapshot, slot); err != nil || waiting != "" {
		t.Fatalf("the exact durable end did not let the issue resume: waiting %q, %v", waiting, err)
	}
	if client.opened != open {
		t.Fatalf("after the exact durable end of its agent, the %s issue's task opened = %t, want %t: a stopped team's task reopens once its agents end (R57), a closed issue's task does not",
			status, client.opened, open)
	}
	if ended, put := client.ends[1]; open && (launch.ExecutionEndedAt == nil || !put || !ended.Equal(*launch.ExecutionEndedAt)) {
		t.Fatalf("the open did not carry the launch's recorded end %v to Dispatch first: put %t at %v", launch.ExecutionEndedAt, put, ended)
	}
	if model := client.models[1]; open && model != "model-of-the-stopped-launch" {
		t.Fatalf("the launch's end reached Dispatch without its recorded model: %q", model)
	}
	c, found, err := st.ReadClaim(ctx, initial.Claim)
	if err != nil || !found || c.State != supervise.StateQueued || c.ProcessEndedAt().IsZero() ||
		!reflect.DeepEqual(c.Locator, initial.ProcessLocator) || c.UnconfirmedInfrastructureStop() != nil {
		t.Fatalf("claim after release = %+v, found %t, %v; want queued with the exact ended locator and no pending Stop", c, found, err)
	}
	t.Run("recorded end with retained locator", func(t *testing.T) {
		checkSuspension(t, "")
	})
	// The remaining cases reconstruct records written before execution scopes were stored.
	clearScope := func(t *testing.T) {
		t.Helper()
		if _, err := st.Pool().Exec(t.Context(), `delete from execution_scopes where claim_token = $1 and generation = $2`,
			c.Token, c.Generation); err != nil {
			t.Fatal(err)
		}
	}
	clearScope(t)
	t.Run("native task keeps scope after its recorded process end", func(t *testing.T) {
		suspendAfterNativeProcessEnd(t, r, st, launch, c, closing, snapshot)
		clearScope(t)
	})
	for _, tc := range []struct {
		name, values string
	}{
		{name: "queued claim without a recorded end", values: "null, generation, process_ended_incarnation"},
		{name: "end from a different generation", values: "now(), generation + 1, process_ended_incarnation"},
		{name: "end from a different incarnation", values: "now(), generation, 'another-process'"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := st.Pool().Exec(t.Context(), `update claims set (process_ended_at, process_ended_generation, process_ended_incarnation)
				= (`+tc.values+`) where token = $1`, initial.Claim); err != nil {
				t.Fatal(err)
			}
			checkSuspension(t, unknown)
		})
	}
}

// formerAgentInAPodOfAnotherName has the issue run in another pod than the one of the former agent, as
// after the issue has taken a warm pod.
func formerAgentInAPodOfAnotherName(t *testing.T, st *store.Store, api *issueSandboxAPI, tasks *workflowRuntime,
	snapshot dispatch.WorkflowSnapshot, launch store.SavedTaskLaunch, loc runtime.Locator, next claim.Token) {
	t.Helper()
	ctx := t.Context()
	record := func(loc runtime.Locator) {
		t.Helper()
		if _, err := st.Pool().Exec(ctx, `update task_agent_launches set process_locator = $2 where binding_id = $1`, launch.BindingID, loc); err != nil {
			t.Fatal(err)
		}
	}
	defer record(loc)
	const name = "legion-warm-7"
	set := func(change func()) {
		api.mu.Lock()
		defer api.mu.Unlock()
		change()
	}
	other, sandbox := loc, *loc.Sandbox
	set(func() {
		owner := map[string]any{"apiVersion": "agents.x-k8s.io/v1beta1", "kind": "Sandbox",
			"metadata": map[string]any{"name": name, "uid": "warm-sandbox"}, "spec": api.objects["sandboxes"][loc.Sandbox.Name]["spec"]}
		api.putLocked("sandboxes", name, owner)
		sandbox.Name, sandbox.PodUID = name, api.createPodLocked(name, owner)
	})
	other.Sandbox, other.Incarnation = &sandbox, runtime.SandboxIncarnation(sandbox.PodUID, sandbox.Generation)
	record(other)
	defer func() {
		// Restore the original pod's recorded process end after the missing-end control below.
		if _, err := st.Pool().Exec(ctx, `update task_agent_launches set ended_at = $2 where binding_id = $1`,
			launch.BindingID, launch.EndedAt); err != nil {
			t.Error(err)
		}
		if _, err := st.Pool().Exec(ctx, `delete from execution_scopes where claim_token = $1 and generation = $2
			and locator->>'incarnation' = $3`, launch.Claim, launch.ProcessGeneration, other.Incarnation); err != nil {
			t.Error(err)
		}
	}()
	now := time.Now()
	tasks.now = func() time.Time { return now }
	defer func() { tasks.now = nil }()
	free := func() (bool, error) {
		t.Helper()
		return tasks.endFormerTaskAgents(ctx, snapshot, launch.Task, next)
	}
	lives := func() {
		t.Helper()
		if uid := api.podUIDOf(name); uid != sandbox.PodUID {
			t.Fatalf("control: the former agent's pod is %q, want %q alive", uid, sandbox.PodUID)
		}
	}
	if free, err := free(); free || !errors.Is(err, wait.ErrWaiting) {
		t.Errorf("another agent may have the task: %t, %v; the former agent's pod has another name than the issue's, and lives", free, err)
	}
	now = now.Add(formerAgentNoticeAfter)
	if free, err := free(); free || !errors.Is(err, wait.ErrWaiting) {
		t.Errorf("another agent may have the task: %t, %v; its architect has heard of the wait, and the former agent's pod lives", free, err)
	}
	lives()
	heard := noticesOfKind(t, st.Pool(), snapshot.Issue, "message-refused")
	// The architect can read the notice after the wait has ended. Its name is then the next pod's.
	wayOut := "If the task still waits, and the pod legion/" + name + " still has the UID " + sandbox.PodUID + ", delete that pod"
	if len(heard) != 1 || !strings.Contains(heard[0].Reason, wayOut) || !strings.Contains(heard[0].Reason, "This was so at "+now.UTC().Format(time.RFC3339)) {
		t.Errorf("the notices are %+v, want one of %s that says %q", heard, now.UTC().Format(time.RFC3339), wayOut)
	}
	// The former agent starts again. The launcher that holds what its last process left is in the warm
	// pod, and its next process starts in the issue's pod of today.
	claimRan := func(at runtime.Locator, ended bool) {
		t.Helper()
		end := ""
		if ended {
			end = at.Incarnation
		}
		if _, err := st.Pool().Exec(ctx, `update claims set locator = $2, process_ended_incarnation = $3 where token = $1`, launch.Claim, at, end); err != nil {
			t.Fatal(err)
		}
	}
	defer claimRan(loc, true)
	startAgain := func() error {
		t.Helper()
		c, found, err := st.ReadClaim(ctx, launch.Claim)
		if err != nil || !found {
			t.Fatalf("read the former agent's claim: %t, %v", found, err)
		}
		return tasks.checkProcessStart(ctx, c)
	}
	claimRan(other, false)
	if err := startAgain(); err != nil {
		t.Errorf("the start of the former agent is held while its process runs: %v", err)
	}
	claimRan(other, true)
	if err := startAgain(); !errors.Is(err, errOwnProcessStays) || !errors.Is(err, supervise.ErrLaunchWaits) {
		t.Errorf("the former agent may start again: %v; its last process ran in a pod of another name than the issue's, and that pod lives", err)
	}
	// Each pass of the task asks its former agents first. That does not forget since when the agent's own
	// start has waited, or its architect would never hear of that wait.
	since, waits := tasks.formerWaits.Load(ownStartWait{launch.TaskLaunch})
	if free, err := tasks.endFormerTaskAgents(ctx, snapshot, launch.Task, launch.Claim); !free || err != nil {
		t.Errorf("the former agent may not have its task again: %t, %v; its start waits, not the task", free, err)
	}
	if still, kept := tasks.formerWaits.Load(ownStartWait{launch.TaskLaunch}); !waits || !kept || still != since {
		t.Errorf("the wait of the agent's start began at %v (%t), and after a pass of the task at %v (%t)", since, waits, still, kept)
	}
	lives()
	claimRan(loc, true)
	set(func() { api.unread = map[string]bool{name: true} })
	if free, err := free(); free || err == nil {
		t.Errorf("another agent may have the task: %t, %v; the cluster does not let the daemon read the former agent's pod", free, err)
	}
	lives()
	set(func() {
		api.unread = nil
		delete(api.objects["sandboxes"], name)
		delete(api.objects["pods"], name)
	})
	if free, err := free(); !free || err != nil {
		t.Errorf("another agent may have the task: %t, %v; the former agent's pod is gone", free, err)
	}
	claimRan(other, true)
	if err := startAgain(); err != nil {
		t.Errorf("the start of the former agent is held: %v; the pod of its last process is gone", err)
	}
	claimRan(loc, true)
	if _, err := st.Pool().Exec(ctx, `update task_agent_launches set ended_at = null where binding_id = $1`, launch.BindingID); err != nil {
		t.Fatal(err)
	}
	if free, err := free(); !free || err != nil {
		t.Errorf("another agent may have the task: %t, %v; the former agent's pod is gone, and no end was recorded before", free, err)
	}
}

func suspendAfterNativeProcessEnd(t *testing.T, r *issueRig, st *store.Store, launch store.SavedTaskLaunch, c supervise.Claim,
	closing store.IssueClose, snapshot dispatch.WorkflowSnapshot) {
	t.Helper()
	ctx := t.Context()
	snapshot.Plan = &dispatch.WorkflowPlan{Tasks: []dispatch.WorkflowTask{snapshot.Attempts[0].Definition}}
	snapshot.Attempts[0].Current = true
	name := "legion-legion-legion-209"
	_, role, ok := c.Token.Cut()
	if !ok {
		t.Fatalf("the native token %s does not identify a launcher", c.Token)
	}
	object := keptIssueSandbox(name, "original-sandbox", closing.Tree, closing.Issue, "Running")
	podTemplate := object["spec"].(map[string]any)["podTemplate"].(map[string]any)
	podTemplate["metadata"] = map[string]any{"labels": map[string]any{"legion.dev/project": r.project}}
	template := podTemplate["spec"].(map[string]any)
	template["containers"] = []any{map[string]any{"name": runtime.IssuePodContainer, "image": "fixture",
		"command": []string{"legion", "launcher", "--role", string(role)}}}
	const launcherToken = "native-scope-test-launcher"
	secret := name + "-" + string(role) + "-boot"
	api := newIssueSandboxAPI(object)
	api.mu.Lock()
	pod := api.createPodLocked(name, object)
	api.putLocked("secrets", secret, map[string]any{
		"apiVersion": "v1", "kind": "Secret",
		"metadata": map[string]any{"name": secret, "namespace": "legion",
			"annotations":     map[string]any{"legion.dev/issue": closing.Issue, "legion.dev/launcher-pod-uid": pod},
			"ownerReferences": []any{map[string]any{"apiVersion": "agents.x-k8s.io/v1beta1", "kind": "Sandbox", "name": name, "uid": "original-sandbox"}}},
		"data": map[string]any{"LAUNCHER_TOKEN": []byte(launcherToken)},
	})
	api.mu.Unlock()
	if pod == "" {
		t.Fatal("the original Sandbox must have a Pod")
	}
	api.run(t)
	rt := issueSandboxRuntime(t, api, st)
	r.sup.deps.Runtime = rt
	t.Cleanup(func() { r.sup.deps.Runtime = r.rt })
	loc := runtime.Locator{Runtime: runtime.RuntimeSandbox, Claim: c.Token, Incarnation: runtime.SandboxIncarnation(pod, c.Generation),
		Sandbox: &runtime.SandboxLocator{Namespace: "legion", Name: name, PodUID: pod, Container: runtime.IssuePodContainer, Generation: c.Generation}}
	if _, err := st.Pool().Exec(ctx, `update task_agent_launches set process_locator = $2 where binding_id = $1`,
		launch.BindingID, loc); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool().Exec(ctx, `update claims set locator = $2, process_ended_incarnation = $3 where token = $1`,
		c.Token, loc, loc.Incarnation); err != nil {
		t.Fatal(err)
	}
	stored, found, err := st.ReadClaim(ctx, c.Token)
	if err != nil || !found || stored.State != supervise.StateQueued || stored.ProcessEndedAt().IsZero() ||
		!reflect.DeepEqual(stored.Locator, &loc) {
		t.Fatalf("expected a queued native claim with a matching stored end: %+v, %t, %v", stored, found, err)
	}
	hello := shimwire.LauncherHello{Role: string(role), Sandbox: name, PodUID: pod, LauncherID: "original-launcher", Token: launcherToken}
	handler, _, declined := rt.LauncherResolver()(hello)
	if declined != "" {
		t.Fatalf("the original Pod's launcher could not identify itself: %s", declined)
	}
	server, peer := net.Pipe()
	t.Cleanup(func() { _ = server.Close(); _ = peer.Close() })
	go handler.ServeLauncher(server, bufio.NewReader(server), shimwire.NewWriter(server))
	launcher := shimwire.NewWriter(peer)
	exited := &shimwire.LauncherExit{Generation: c.Generation}
	if err := launcher.WriteFrame(shimwire.LauncherState{LastExit: exited,
		Child: &shimwire.LauncherChild{Generation: c.Generation, PID: 42}}); err != nil {
		t.Fatal(err)
	}
	if ended, err := rt.TaskScopeEnd(ctx, loc, c.Generation); ended || err != nil {
		t.Fatalf("the original Pod's task scope should still block removal: ended %t, error %v", ended, err)
	}
	// The work the agent left in its launcher's scope keeps its released task closed (R57).
	work := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatchProject: snapshot.Project, projectID: r.project, outbox: &outbox{supervisor: r.sup}}
	if waiting, err := work.closedTaskGrantWait(ctx, snapshot, snapshot.Tasks[0]); waiting == "" || err != nil {
		t.Fatalf("the released task may open while the work its agent left still runs: waiting %q, error %v", waiting, err)
	}
	runner := &outbox{supervisor: r.sup, project: r.project, dispatchProject: snapshot.Project, trees: st, log: quietLogger(),
		dispatch: nativeScopeSnapshotClient{snapshot: &snapshot}}
	row := record.OutboxRow{Issue: closing.Issue, ID: closing.Row}
	value := record.IssueSuspend{Tree: closing.Tree, Generation: closing.IssueGeneration, TreeGeneration: closing.TreeGeneration}
	next := mustClaimToken(t, snapshot.Issue, claim.RoleReviewer)
	tasks := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatchProject: snapshot.Project, projectID: r.project, outbox: runner}
	if free, err := tasks.endFormerTaskAgents(ctx, snapshot, launch.Task, next); free || !errors.Is(err, wait.ErrWaiting) {
		t.Errorf("another agent may have the task: %t, %v; the former agent's program has exited, and its launcher still holds what the program left", free, err)
	}
	// The former agent's own next start waits as well. Its machine makes the check under its lock, before
	// it lets the last process go: the claim keeps its generation and the locator of that process.
	errStartChecked := errors.New("the check before the start passed")
	startOnMachine := func() error {
		t.Helper()
		deps := r.sup.deps
		deps.CheckProcessStart = func(ctx context.Context, c supervise.Claim) error {
			if err := tasks.checkProcessStart(ctx, c); err != nil {
				return err
			}
			return errStartChecked
		}
		held := stored
		held.StoppedStartRow, held.Over = 0, false
		m, err := supervise.NewMachine(ctx, deps, held)
		if err != nil {
			t.Fatalf("build the former agent's machine: %v", err)
		}
		err = m.StartTaskProcess(ctx, "", false, supervise.EndsWithIssue, nil)
		if after := m.Claim(); after.Generation != held.Generation || !reflect.DeepEqual(after.Locator, held.Locator) {
			t.Errorf("the start moved the claim from generation %d at %+v to generation %d at %+v", held.Generation, held.Locator, after.Generation, after.Locator)
		}
		return err
	}
	if err := tasks.checkProcessStart(ctx, stored); !errors.Is(err, errOwnProcessStays) {
		t.Errorf("the native start check returned %v, want the former agent's scope to hold it", err)
	}
	if err := startOnMachine(); !errors.Is(err, supervise.ErrLaunchWaits) {
		t.Errorf("the former agent's start returned %v while its launcher still holds what the program left", err)
	}
	// A start of the former agent for another task counts its claim up before any launcher takes it.
	countUp := func(by int) {
		t.Helper()
		if _, err := st.Pool().Exec(ctx, `update claims set generation = generation + $2 where token = $1`, c.Token, by); err != nil {
			t.Fatal(err)
		}
	}
	countUp(1)
	if free, err := tasks.endFormerTaskAgents(ctx, snapshot, launch.Task, next); free || !errors.Is(err, wait.ErrWaiting) {
		t.Errorf("another agent may have the task: %t, %v; a newer start of the former agent hid what its launcher still holds", free, err)
	}
	countUp(-1)
	// The daemon itself retires a launch whose program has exited, before it starts the next one.
	retired := snapshot
	retired.Attempts = slices.Clone(snapshot.Attempts)
	retired.Attempts[0].Launches = []dispatch.WorkflowLaunch{{Number: launch.Launch, Retired: true}}
	if free, err := tasks.endFormerTaskAgents(ctx, retired, launch.Task, next); free || !errors.Is(err, wait.ErrWaiting) {
		t.Errorf("another agent may have the task: %t, %v; the launch is retired, and its launcher still holds what the program left", free, err)
	}
	// A checkout that failed takes the generation from the launch and leaves its locator.
	recordGeneration := func(generation uint64) {
		t.Helper()
		if _, err := st.Pool().Exec(ctx, `update task_agent_launches set process_generation = $2 where binding_id = $1`, launch.BindingID, generation); err != nil {
			t.Fatal(err)
		}
	}
	recordGeneration(0)
	if free, err := tasks.endFormerTaskAgents(ctx, snapshot, launch.Task, next); free || !errors.Is(err, wait.ErrWaiting) {
		t.Errorf("another agent may have the task: %t, %v; the launch keeps no generation, and its launcher still holds what the program left", free, err)
	}
	recordGeneration(c.Generation)
	formerAgentInAPodOfAnotherName(t, st, api, tasks, snapshot, launch, loc, next)
	err = runner.suspendIssue(ctx, row, value)
	if got := api.podUIDOf(name); got != pod {
		t.Errorf("suspension changed original Pod %q to %q while its native task scope was unsettled", pod, got)
	}
	if !errors.Is(err, wait.ErrWaiting) {
		t.Errorf("suspension returned %v, want a wait for native task scope", err)
	}

	if err := st.OpenExecutionScope(ctx, runtime.ExecutionScope{
		Claim: c.Token, Generation: c.Generation, Project: c.Project, Issue: c.Issue, Tree: c.Tree,
		StartBinding: launch.BindingID, Locator: &loc,
	}); err != nil {
		t.Fatal(err)
	}
	if err := startOnMachine(); !errors.Is(err, supervise.ErrLaunchWaits) {
		t.Errorf("the former agent's start with an open native scope returned %v, want the exact scope to hold it", err)
	}

	exited.ScopeEnded = true
	if err := launcher.WriteFrame(shimwire.LauncherState{LastExit: exited}); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the launcher reports the exact native generation drained", func() bool {
		ended, err := rt.NativeTaskScopeEnd(ctx, loc, c.Generation, nil)
		return err == nil && ended
	})
	if waiting, err := work.closedTaskGrantWait(ctx, snapshot, snapshot.Tasks[0]); waiting != "" || err != nil {
		t.Fatalf("the released task may not open after its agent and the work it left ended: waiting %q, error %v", waiting, err)
	}
	for _, generation := range []uint64{0, c.Generation} {
		recordGeneration(generation)
		if free, err := tasks.endFormerTaskAgents(ctx, snapshot, launch.Task, next); !free || err != nil {
			t.Errorf("another agent may have the task after the former agent's end: %t, %v; the launch keeps the generation %d", free, err, generation)
		}
	}
	if err := startOnMachine(); !errors.Is(err, errStartChecked) {
		t.Errorf("the start of the former agent did not pass its check after the end of what its program left: %v", err)
	}
	if err := runner.suspendIssue(ctx, row, value); err != nil {
		t.Fatalf("suspend after the original native scope drained: %v", err)
	}
	if got := api.podUIDOf(name); got != "" || api.mode(name) != "deleted" {
		t.Fatalf("the original Pod and Sandbox remain after native scope settlement: Pod %q, Sandbox %s", got, api.mode(name))
	}

	if _, err := st.Pool().Exec(ctx, `update claims set last_start_row = $2 where token = $1`, c.Token, closing.Row+1); err != nil {
		t.Fatalf("record a newer start for the replacement Pod: %v", err)
	}
	defer func() {
		if _, err := st.Pool().Exec(ctx, `update claims set last_start_row = $2 where token = $1`, c.Token, stored.LastStartRow); err != nil {
			t.Errorf("restore the prior start row for the remaining liveness cases: %v", err)
		}
	}()
	replacementSandbox := keptIssueSandbox(name, "replacement-sandbox", closing.Tree, closing.Issue, "Running")
	replacementSandbox["spec"] = object["spec"]
	api.mu.Lock()
	api.putLocked("sandboxes", name, replacementSandbox)
	replacement := api.createPodLocked(name, replacementSandbox)
	api.mu.Unlock()
	if replacement == "" || replacement == pod {
		t.Fatalf("need a different Pod for the stale suspension, got %q", replacement)
	}
	if err := runner.suspendIssue(ctx, row, value); err != nil {
		t.Fatalf("replay the old suspension against a replacement: %v", err)
	}
	if got := api.podUIDOf(name); got != replacement || api.mode(name) != "Running" {
		t.Fatalf("the old scope settlement changed replacement Pod %q to %q (Sandbox %s)", replacement, got, api.mode(name))
	}
}

type nativeScopeSnapshotClient struct {
	dispatch.Client
	snapshot *dispatch.WorkflowSnapshot
}

func (c nativeScopeSnapshotClient) WorkflowSnapshot(_ context.Context, issue string) (dispatch.WorkflowSnapshot, error) {
	if issue != c.snapshot.Issue {
		return dispatch.WorkflowSnapshot{}, errors.New("read the wrong issue's task assignment")
	}
	return *c.snapshot, nil
}

type taskReleaseProbeRuntime struct {
	*fake.Runtime
	aliveLocator atomic.Pointer[runtime.Locator]
	scopeProved  atomic.Bool
}

func (r *taskReleaseProbeRuntime) ExecutionScopeEnd(ctx context.Context, loc runtime.Locator, generation uint64) (runtime.ExecutionScopeEndKind, error) {
	if !r.scopeProved.Load() {
		return "", nil
	}
	return r.Runtime.ExecutionScopeEnd(ctx, loc, generation)
}

func (r *taskReleaseProbeRuntime) Probe(ctx context.Context, locator runtime.Locator) (runtime.Observation, error) {
	observation, err := r.Runtime.Probe(ctx, locator)
	if other := r.aliveLocator.Load(); other != nil && observation.Kind == runtime.Alive {
		observation.Locator = *other
	}
	return observation, err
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
		return work.openEndedTaskGrant(t.Context(), client, issue, "older-team", closed, true)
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
	if err := work.openEndedTaskGrant(ctx, first, source, team.TeamRun, closed, true); !errors.Is(err, io.ErrUnexpectedEOF) || !loss.lost {
		t.Fatalf("Open with a lost execution end response returned %v", err)
	}
	after, err := st.ReadTaskLaunch(ctx, key, team.TeamRun)
	if err != nil || after.ScopeEnd == nil || after.ScopeEnd.Kind != report.TaskScopeNotStarted || after.ScopeEnd.At.Before(parkedAt) ||
		after.ExecutionEndedAt == nil || !after.ExecutionEndedAt.Equal(parkedAt) {
		t.Fatalf("read the distinct durable no-start proof after response loss: %+v, %v", after, err)
	}
	retry := dispatch.New(server.URL, 1, server.Client().Transport)
	restarted := &workflowRuntime{bootStore: st, dispatch: retry}
	err = restarted.openEndedTaskGrant(ctx, retry, source, team.TeamRun, closed, true)
	mu.Lock()
	prematureOpens := opens
	mu.Unlock()
	if err == nil || prematureOpens != 0 {
		t.Fatalf("the old server's empty reply permitted %d Open requests: %v", prematureOpens, err)
	}
	if err := restarted.openEndedTaskGrant(ctx, retry, source, team.TeamRun, closed, true); err != nil {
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
	ends    map[uint64]time.Time
	models  map[uint64]string
}

func (c *taskReleaseTestClient) PutTaskLaunchExecution(_ context.Context, issue, attempt string, number uint64, execution report.LaunchExecution) error {
	if issue != custodyTestIssue || attempt != custodyTestAttempt || execution.TeamRun != c.team || execution.BindingID == "" ||
		execution.EndedAt == nil {
		return &dispatch.Error{Status: http.StatusConflict, Code: "TASK_EXECUTION_CONFLICT"}
	}
	if c.ends == nil {
		c.ends = map[uint64]time.Time{}
	}
	c.ends[number] = *execution.EndedAt
	if execution.ExecutionModel != nil {
		if c.models == nil {
			c.models = map[uint64]string{}
		}
		c.models[number] = *execution.ExecutionModel
	}
	return nil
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

func (c *taskReleaseTestClient) EventsPage(_ context.Context, issue string, after int64) (dispatch.EventPage, error) {
	if issue != custodyTestIssue || after != 0 {
		return dispatch.EventPage{Last: after}, nil
	}
	parked, err := json.Marshal(map[string]any{"seq": 1, "issue_key": issue, "type": "issue.updated", "created_at": time.Unix(1, 0).UTC(),
		"payload": map[string]any{"key": issue, "status": "backlog", "labels": []string{"legion"}, "changed": []string{"status"}}})
	return dispatch.EventPage{Events: []json.RawMessage{parked}, Last: 1}, err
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
	if ended, put := c.ends[1]; launch.ExecutionEndedAt != nil && (!put || !ended.Equal(*launch.ExecutionEndedAt)) {
		return dispatch.TaskRelease{}, errors.New("the daemon opened custody before the launch's recorded end reached Dispatch")
	}
	c.opened = true
	return dispatch.TaskRelease{Task: task, ReleaseID: custodyTestRelease}, nil
}

type taskConfirmationTestClient struct {
	dispatch.Client
	dispatch.TaskWorkflowClient
	dispatch.TaskLaunchTextClient
	team             string
	acceptedRevision int64
	confirmations    int
	reviewBase       string
}

func (*taskConfirmationTestClient) WorkflowSnapshot(context.Context, string) (dispatch.WorkflowSnapshot, error) {
	return dispatch.WorkflowSnapshot{}, &dispatch.Error{Status: http.StatusNotFound}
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
