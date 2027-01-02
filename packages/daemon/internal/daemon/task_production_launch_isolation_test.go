package daemon

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

func TestNativeProductionLaunchLeavesReviewerWorkspaceUnread(t *testing.T) {
	t.Parallel()
	testNativeProductionLaunch(t, "", false, false)
}

func TestATaskStartThatWaitsForReportsIsTriedAgainWhileItsPodLives(t *testing.T) {
	t.Parallel()
	testNativeProductionLaunch(t, "", false, true)
}

func TestNativeProductionLaunchUsesTheConfirmedProtectedJoin(t *testing.T) {
	t.Parallel()
	testNativeProductionLaunch(t, "", true, false)
}

func TestNativeProductionLaunchRecoversAcrossItsClaimWrite(t *testing.T) {
	t.Parallel()
	for _, cut := range []string{"before_write", "after_write", "after_binding", "unmarked", "successor_bound_during_lookup"} {
		t.Run(cut, func(t *testing.T) { testNativeProductionLaunch(t, cut, false, false) })
	}
}

func TestNativeSandboxTaskKeepsItsPendingLaunchAcrossRestart(t *testing.T) {
	t.Parallel()
	t.Run("room", func(t *testing.T) { testNativeProductionLaunch(t, "native_room", false, false) })
	t.Run("no_room", func(t *testing.T) { testNativeProductionLaunch(t, "native_no_room", false, false) })
}

func TestThePodFailureStopEndsAPreparedNativeTaskStart(t *testing.T) {
	t.Parallel()
	p := newProducingLaunchRig(t)
	p.w.limits.LaunchFailures = 3
	p.sup.deps.CheckProcessStart = p.w.checkProcessStart
	p.sup.deps.Specs = pacedPodSpecs{}
	pods := &productionPodRuntime{Runtime: p.rt, startPod: newProductionPod}
	p.sup.deps.Runtime = pods
	counter := failedPodRig{t: t, w: p.w, pool: p.st.Pool()}
	worker := mustClaimToken(t, p.issue, claim.RoleImplementer)
	at := time.Now().UTC()
	fail := func(uid string) {
		at = at.Add(time.Second)
		counter.record(runtime.PodFailure{Issue: p.issue, Claim: worker, PodUID: uid, WaitedIn: uid, At: at, Cause: "pod failed"})
	}
	fail("first-pod")
	fail("second-pod")
	var preparedBinding string
	pods.afterPrepare = func() {
		prepared := p.launch()
		if prepared.PreparedPod == nil || prepared.ProcessLocator != nil || prepared.ProcessGeneration == 0 {
			t.Fatalf("the launch was not prepared when the third pod failure arrived: %+v", prepared)
		}
		preparedBinding = prepared.BindingID
		fail("third-pod")
	}
	snapshot, err := p.dispatch.WorkflowSnapshot(p.ctx, p.issue)
	if err != nil {
		t.Fatal(err)
	}
	reconcile := func() {
		t.Helper()
		if err := p.w.launchSelectedTask(p.ctx, snapshot, snapshot.Tasks[0]); err != nil && !errors.Is(err, errPodTriesStopped) {
			t.Fatal(err)
		}
	}
	reconcile()
	if preparedBinding == "" {
		t.Fatal("the first two failures kept the start from reaching preparation")
	}
	if starts := len(p.rt.CallsOf("Spawn")); starts != 0 {
		t.Fatalf("the third failure let the prepared task start %d times", starts)
	}
	reconcile()
	launch := p.launch()
	c, found, err := p.st.ReadClaim(p.ctx, launch.Claim)
	if err != nil || !found || c.State != supervise.StateQueued || c.Locator != nil || c.Budgets.LaunchFailures != 0 ||
		launch.BindingID != preparedBinding || launch.ProcessGeneration != 0 || launch.PreparedPod != nil ||
		launch.ProcessLocator != nil || len(p.rt.CallsOf("Spawn")) != 0 {
		t.Fatalf("after recovering the stopped start: state %s, claim process %v, found %t, launch %+v, starts %d, error %v",
			c.State, c.Locator, found, launch, len(p.rt.CallsOf("Spawn")), err)
	}
}

func testNativeProductionLaunch(t *testing.T, cut string, joined, forReports bool) {
	t.Helper()
	ctx := t.Context()
	nativeSlot := cut == "native_room" || cut == "native_no_room"
	availablePod := newProductionPod
	if cut == "native_room" {
		availablePod = oldProductionPod
	}
	const repo, reviewerAgent, model = "acme/widgets", "review-worker", "first/first-model"
	const task = "generated/production/1/default/second"
	const pull = 42
	head, merge := strings.Repeat("a", 40), strings.Repeat("b", 40)
	st := taskCustodyTestStore(t)
	r := newIssueRig(t)
	var waitClock *heldClock
	if cut == "native_no_room" {
		waitClock = &heldClock{}
		r.sup.deps.Clock = waitClock
	}
	r.sup.store, r.sup.deps.Store = st, st
	pods := &productionPodRuntime{Runtime: r.rt, nativeSlot: nativeSlot, startPod: availablePod, forReports: forReports}
	r.sup.deps.Runtime = pods
	r.sup.deps.TaskClaim, r.sup.deps.TaskProcessHeld = st.HasTaskClaim, st.TaskProcessHeld
	stateDir := t.TempDir()
	composer, err := prompts.New(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	r.sup.deps.Specs = specs{stateDir: stateDir, project: r.project, prompts: composer, models: []string{model}}
	_, err = st.OpenTreeLifecycle(ctx, r.project, custodyTestIssue, treelifecycle.AuthorityWorkflow)
	if err != nil {
		t.Fatal(err)
	}
	reviewer, err := claim.AgentToken(r.project, custodyTestIssue, reviewerAgent)
	if err != nil {
		t.Fatal(err)
	}
	prior, _, err := createPinnedForTest(t, r.sup, ctx, supervise.Claim{Token: reviewer, Project: r.project,
		Issue: custodyTestIssue, Tree: custodyTestIssue, Role: claim.RoleReviewer,
		State: supervise.StateQueued})
	if err != nil {
		t.Fatal(err)
	}
	reviewerConn := fake.NewConn()
	r.conns.Register(reviewer, reviewerConn)
	place := report.Placement{Workspace: "issue", PlaceKey: custodyTestIssue, Repository: repo}
	reviewSpec := taskLaunchSpec{Definition: dispatch.WorkflowTask{ID: "review", Role: "reviewer",
		Agent: reviewerAgent, Repository: repo, Model: model}, Placement: place}
	if err := prior.Handle(withTaskLaunch(ctx, reviewSpec), supervise.RequestSpawn{Claim: reviewer}); err != nil {
		t.Fatal(err)
	}
	r.sayReady(reviewer, prior)
	before := prior.Claim()
	if before.Session == "" || before.Locator == nil {
		t.Fatalf("the reviewer has no live session: %+v", before)
	}

	// Each fake channel must observe a read before its absence can establish isolation.
	_, _ = reviewerConn.WorkspaceWork(ctx, custodyTestIssue, time.Second, nil)
	_, _ = r.rt.WorkspaceWork(ctx, custodyTestIssue, reviewer, nil)
	_, _ = r.rt.PodWorkspaceWork(ctx, custodyTestIssue, nil)
	workspaceReads := func() [3]int {
		return [3]int{len(reviewerConn.WorkspaceWorkReads()), len(r.rt.CallsOf("WorkspaceWork")), len(r.rt.CallsOf("PodWorkspaceWork"))}
	}
	baseline := workspaceReads()
	if baseline != [3]int{1, 1, 1} {
		t.Fatalf("the three workspace controls recorded %v, want one read per channel", baseline)
	}

	take, err := st.ReserveTaskTake(ctx, custodyTestIssue, task, 5)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
		t.Fatal(err)
	}
	definition := dispatch.WorkflowTask{ID: task, Role: "tester", Type: "production", Repository: repo, PullRequest: pull, Model: model}
	if nativeSlot {
		definition.Type = ""
	}
	attempt := dispatch.WorkflowAttempt{ID: custodyTestAttempt, TaskKey: task, TeamRun: take.TeamRun, Definition: definition, Current: true}
	snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true, Status: "in_progress", Labeled: true,
		Attempts: []dispatch.WorkflowAttempt{attempt}, PullRequests: []dispatch.WorkflowPull{{Repository: repo, Number: pull,
			Head: head, Merge: merge, State: "merged", Base: "main", Protected: true}}}
	slot := dispatch.WorkflowTaskSlot{ID: task, Key: task, TeamRun: take.TeamRun, Attempt: custodyTestAttempt, ReadinessRevision: 6, LaunchReady: true}
	place.Revision, place.PullRequest = merge, pull
	snapshot.Tasks = []dispatch.WorkflowTaskSlot{slot}
	snapshot.Revision = slot.ReadinessRevision
	if _, err := st.Pool().Exec(ctx, "update issues set last_dispatch_seq = $2 where key = $1", custodyTestIssue, snapshot.Revision); err != nil {
		t.Fatal(err)
	}
	if joined {
		snapshot.PullRequests[0].Merge = strings.Repeat("c", 40)
		snapshot.PullRequests[0].Protected = false
	}
	client := &nativeProductionLaunchDispatch{team: take.TeamRun, placement: place, snapshot: snapshot}
	w := &workflowRuntime{pool: st.Pool(), bootStore: st, records: record.NewStore(), dispatch: client, dispatchProject: "LEGION", projectID: r.project,
		outbox: &outbox{supervisor: r.sup}, log: quietLogger(), issueReconcileWake: make(chan struct{}, 1)}
	offered := make(chan error, 1)
	newQueue := func() *taskIssueQueue {
		t.Helper()
		queue, err := newTaskIssueQueue(w, client, func(ctx context.Context, read dispatch.WorkflowSnapshot) error {
			err := w.launchSelectedTask(ctx, read, read.Tasks[0])
			offered <- err
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return queue
	}
	w.taskIssues = newQueue()
	pods.held = true
	launching := ctx
	var fault *productionClaimWriteFault
	if cut != "" && cut != "native_no_room" {
		var interrupt context.CancelFunc
		launching, interrupt = context.WithCancel(ctx)
		defer interrupt()
		fault = &productionClaimWriteFault{Store: st, before: cut == "before_write", interrupt: interrupt}
		r.sup.deps.Store = fault
	}
	startErr := w.launchSelectedTask(launching, snapshot, slot)
	held, found, err := st.LatestTaskLaunch(ctx, custodyTestIssue, task, custodyTestAttempt)
	if err != nil || !found || held.ProcessGeneration != 0 || held.ProcessLocator != nil {
		t.Fatalf("the held launch bound a process: %+v found=%t err=%v", held, found, err)
	}
	if startErr != nil && (fault == nil || !errors.Is(launching.Err(), context.Canceled)) {
		t.Fatal(startErr)
	}
	if fault != nil || nativeSlot {
		if fault != nil && !fault.reached || len(r.rt.CallsOf("Spawn")) != 1 {
			t.Fatalf("the restart must come before any process for the selected task, spawns=%v", r.rt.CallsOf("Spawn"))
		}
		saved, ok, err := st.ClaimOfProject(ctx, r.project, held.Claim)
		if err != nil || !ok || saved.Locator != nil {
			t.Fatalf("read the exact persisted production claim: %+v found=%t err=%v", saved, ok, err)
		}
		wantState, wantBinding := supervise.StateLaunching, held.BindingID
		if cut == "native_no_room" {
			wantState = supervise.StateQueued
		}
		if fault != nil && fault.before {
			wantState, wantBinding = supervise.StateQueued, ""
		}
		if saved.State != wantState || (saved.Generation == 0) != (fault != nil && fault.before) || saved.NativeTaskStartBinding != wantBinding {
			t.Fatalf("saved production state=%s generation=%d binding=%q, want %s with binding %q on this side of the write",
				saved.State, saved.Generation, saved.NativeTaskStartBinding, wantState, wantBinding)
		}
		if cut == "after_binding" {
			if err := st.BindTaskProcess(ctx, held, saved.Generation); err != nil {
				t.Fatal(err)
			}
		}
		if cut == "unmarked" || cut == "successor_bound_during_lookup" {
			saved.NativeTaskStartBinding = ""
			if _, err := st.PutClaim(ctx, saved); err != nil {
				t.Fatal(err)
			}
		}
		old := r.sup
		old.stop()
		restarted := newSupervisor(ctx, st, old.project, old.dispatchProject, old.stateDir, old.log)
		restarted.deps = old.deps
		restarted.deps.Store, restarted.deps.Conns = st, fake.NewConns()
		t.Cleanup(restarted.stop)
		if _, err := restarted.restore(ctx, []supervise.Claim{saved}); err != nil {
			t.Fatal(err)
		}
		w.outbox.supervisor = restarted
		w.taskIssues = newQueue()
		pods.findErr = errors.New("the production launcher has not reported in the held reviewer Pod")
		recovered, ok := restarted.Machine(held.Claim)
		if !ok {
			t.Fatal("the supervisor did not restore the production claim")
		}
		boot := supervision{supervisor: restarted, runtime: pods}
		if cut == "successor_bound_during_lookup" {
			pods.findErr = nil
			pods.duringFind = func() {
				released, err := recovered.ReleaseUnfinishedLaunch(ctx)
				if err != nil || !released {
					t.Fatalf("the other recovery did not requeue generation %d: released=%t error=%v", saved.Generation, released, err)
				}
				starting, interrupt := context.WithCancel(ctx)
				defer interrupt()
				pods.held = false
				pods.afterPrepare = interrupt
				if err := w.launchSelectedTask(starting, snapshot, slot); !errors.Is(err, context.Canceled) {
					t.Fatalf("interrupt the successor after binding and before launch: %v", err)
				}
			}
		}
		exact, err := boot.recoverUnfinishedTaskProcess(ctx, recovered, true)
		if cut == "successor_bound_during_lookup" {
			latest, ok, readErr := st.LatestTaskLaunch(ctx, custodyTestIssue, task, custodyTestAttempt)
			current := recovered.View().Claim
			if err != nil || !exact || readErr != nil || !ok || latest.BindingID != held.BindingID ||
				latest.ProcessGeneration != saved.Generation+1 || current.Generation != latest.ProcessGeneration ||
				current.State != supervise.StateLaunching || len(pods.finds) != 1 || pods.finds[0] != saved.Generation ||
				len(r.rt.CallsOf("Spawn")) != 1 {
				t.Fatalf("lookup of generation %d released or affected its bound successor: state=%s claim=%d binding=%+v lookups=%v lookupErr=%v readErr=%v",
					saved.Generation, current.State, current.Generation, latest, pods.finds, err, readErr)
			}
			return
		}
		if cut == "after_binding" || cut == "unmarked" {
			if !exact || !errors.Is(err, pods.findErr) || len(pods.finds) != 1 || pods.finds[0] != saved.Generation ||
				recovered.View().Claim.State != supervise.StateLaunching || len(r.rt.CallsOf("Spawn")) != 1 {
				t.Fatalf("%s must remain on the exact unavailable process lookup: exact=%t err=%v lookups=%v", cut, exact, err, pods.finds)
			}
			return
		}
		if err != nil || !exact || recovered.View().Claim.State != supervise.StateQueued || len(pods.finds) != 0 {
			t.Fatalf("unbound production must recover its own reservation: exact=%t state=%s err=%v lookups=%v",
				exact, recovered.View().Claim.State, err, pods.finds)
		}
		if cut == "native_no_room" {
			if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil {
				t.Fatalf("reconcile the saved launch while its role slot is still absent: %v", err)
			}
			waiting, err := st.ReadTaskLaunch(ctx, held.TaskLaunch, held.TeamRun)
			if err != nil || waiting.TaskLaunchProof != held.TaskLaunchProof || waiting.Claim != held.Claim ||
				waiting.ProcessGeneration != 0 || waiting.ProcessLocator != nil || waiting.Session != "" ||
				len(r.rt.CallsOf("Spawn")) != 1 {
				t.Fatalf("the same reservation must still wait without a process: before %+v, after %+v, err=%v", held, waiting, err)
			}
		} else {
			w.taskIssues.deferRead(intake.IssueHint{Issue: snapshot.Issue, Revision: snapshot.Revision})
		}
	}
	m, unpin, found, err := w.outbox.supervisor.MachineOf(ctx, held.Claim)
	if err != nil || !found {
		t.Fatalf("read the held production claim: found=%t err=%v", found, err)
	}
	defer unpin()
	first := m.View().Claim
	if first.State != supervise.StateQueued || first.Locator != nil || first.Budgets.LaunchFailures != 0 ||
		(fault == nil && (first.AwaitsPod == nil || first.AwaitsPod.Sandbox == nil || first.AwaitsPod.Sandbox.PodUID != oldProductionPod)) {
		t.Fatalf("the held task did not wait for its exact Pod without charging a start: %+v", first)
	}
	if waitClock != nil {
		waitClock.advance(time.Second)
		if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil {
			t.Fatalf("retry the same native task while its Pod still lacks the slot: %v", err)
		}
		again := m.View().Claim
		if first.AwaitsPodSince.IsZero() || !again.AwaitsPodSince.Equal(first.AwaitsPodSince) ||
			again.AwaitsPod == nil || again.AwaitsPod.Sandbox == nil || again.AwaitsPod.Sandbox.PodUID != oldProductionPod ||
			len(r.rt.CallsOf("Spawn")) != 1 {
			t.Fatalf("retry changed the wait for the same Pod: initial %+v, retried %+v", first, again)
		}
	}
	if fault == nil {
		// The pod that refused the start is still the issue's pod, so the reoffered read of the task starts
		// nothing and keeps its reoffer, for a pod that goes without a round; once the pod is replaced, the next
		// read starts the tester there. A pod that only keeps reports has no round to wait for, so each read
		// tries the start.
		tried := 1
		if forReports || cut == "native_no_room" {
			tried = 2
		}
		w.taskIssues.retry(ctx)
		if err := testwait.Receive(t, "the native retry queue to reoffer the held production attempt", offered); err != nil {
			t.Fatal(err)
		}
		if pods.podStarts != tried || m.View().Claim.State != supervise.StateQueued {
			t.Fatalf("a read while the refusing pod lives tried %d production starts in all, want %d; claim %+v",
				pods.podStarts, tried, m.View().Claim)
		}
	}

	if !w.taskIssues.owesRetry() {
		t.Fatal("the native Pod wait did not schedule a bounded workflow reoffer")
	}
	pods.held = false
	w.taskIssues.retry(ctx)
	if err := testwait.Receive(t, "the native retry queue to reoffer the production attempt", offered); err != nil {
		t.Fatal(err)
	}
	launch, found, err := st.LatestTaskLaunch(ctx, custodyTestIssue, task, custodyTestAttempt)
	if err != nil || !found || launch.Claim == reviewer || launch.Launch != 1 || launch.BindingID == "" ||
		launch.ProcessGeneration == 0 || launch.ProcessLocator == nil || launch.ProcessLocator.Claim != launch.Claim {
		t.Fatalf("production verification did not start a distinct, bound worker: %+v found=%t err=%v", launch, found, err)
	}
	current := m.View().Claim
	if launch.TaskLaunch != held.TaskLaunch || launch.TaskLaunchProof != held.TaskLaunchProof || launch.Claim != held.Claim ||
		!nativeSlot && launch.ProcessGeneration <= first.Generation ||
		launch.ProcessGeneration != current.Generation || current.AwaitsPod != nil ||
		pods.prepared == nil || !reflect.DeepEqual(launch.ProcessLocator, pods.prepared) ||
		!reflect.DeepEqual(current.Locator, pods.prepared) {
		t.Fatalf("retry changed the selected launch or left its Pod wait standing: held %+v, next %+v", held, launch)
	}
	spawns := r.rt.CallsOf("Spawn")
	if len(spawns) != 2 || spawns[1].Spec.Claim != launch.Claim || spawns[1].Spec.Role != claim.RoleTester ||
		spawns[1].Spec.Generation != launch.ProcessGeneration || spawns[1].Spec.Model != model ||
		spawns[1].Spec.ReviewHead != merge || spawns[1].Spec.Repository.String() != repo || spawns[1].Spec.WaitForPodRound == nativeSlot {
		t.Fatalf("expected the reviewer and one production tester at %s with model %s, got %+v", merge, model, spawns)
	}
	after := prior.Claim()
	if after.Session != before.Session || !reflect.DeepEqual(before.Locator, after.Locator) ||
		len(reviewerConn.Prompts()) != 0 || len(r.rt.CallsOf("Stop")) != 0 {
		t.Fatalf("the production launch disturbed the reviewer: before %+v, after %+v", before, after)
	}
	if afterReads := workspaceReads(); afterReads != baseline {
		t.Fatalf("the production launch read the reviewer workspace: before %v, after %v", baseline, afterReads)
	}
}

type productionClaimWriteFault struct {
	supervise.Store
	before    bool
	reached   bool
	interrupt context.CancelFunc
}

func (f *productionClaimWriteFault) PutClaim(ctx context.Context, c supervise.Claim) (bool, error) {
	if f.reached || c.Role != claim.RoleTester || c.State != supervise.StateLaunching {
		return f.Store.PutClaim(ctx, c)
	}
	f.reached = true
	if f.before {
		f.interrupt()
		return false, context.Canceled
	}
	over, err := f.Store.PutClaim(ctx, c)
	f.interrupt()
	return over, err
}

const oldProductionPod = "review-pod"
const newProductionPod = "updated-pod"

type productionPodRuntime struct {
	*fake.Runtime
	held         bool
	nativeSlot   bool
	startPod     string
	prepared     *runtime.Locator
	forReports   bool
	replaced     bool
	podStarts    int
	findErr      error
	finds        []uint64
	duringFind   func()
	afterPrepare func()
}

func (r *productionPodRuntime) IssuePod(string) (string, bool) {
	if r.held || r.forReports && !r.replaced {
		return oldProductionPod, true
	}
	return r.startPod, true
}

func (*productionPodRuntime) TaskPodPlacement(context.Context, string, claim.Agent, claim.Role) (string, runtime.PodLack, error) {
	return "", runtime.PodLack{}, errors.New("the local task must not request an outside slot")
}

func (r *productionPodRuntime) FindTaskProcess(ctx context.Context, worker claim.Token, generation uint64) (runtime.Locator, bool, error) {
	r.finds = append(r.finds, generation)
	if r.duringFind != nil {
		r.duringFind()
		return runtime.Locator{}, false, nil
	}
	if r.findErr != nil {
		return runtime.Locator{}, false, r.findErr
	}
	return r.Runtime.FindTaskProcess(ctx, worker, generation)
}

func (r *productionPodRuntime) Spawn(ctx context.Context, spec runtime.SpawnSpec) (runtime.Locator, error) {
	if spec.WaitForPodRound || r.nativeSlot && spec.Role == claim.RoleTester {
		r.podStarts++
		pod := runtime.Locator{
			Claim: spec.Claim, Runtime: runtime.RuntimeSandbox,
			Incarnation: runtime.SandboxIncarnation(r.startPod, spec.Generation),
			Sandbox: &runtime.SandboxLocator{
				Namespace: "test", Name: "issue-sandbox", Container: runtime.IssuePodContainer,
				PodUID: r.startPod, Generation: spec.Generation,
			},
		}
		if r.held {
			pod.Sandbox.PodUID = oldProductionPod
			pod.Incarnation = runtime.SandboxIncarnation(oldProductionPod, spec.Generation)
			wait := &runtime.AwaitingPodRound{Pod: pod, Reason: "superseded disk shape", ForReports: r.forReports}
			if r.nativeSlot {
				wait.Reason = "the pod has no launcher for the selected role"
				return runtime.Locator{}, wait
			}
			return runtime.Locator{}, errors.Join(runtime.ErrTaskPodHeld, wait)
		}
		if spec.PrepareTaskPodStart == nil {
			return runtime.Locator{}, errors.New("the production launch has no preparation at the selected Pod")
		}
		if err := spec.PrepareTaskPodStart(ctx, pod); err != nil {
			return runtime.Locator{}, errors.Join(runtime.ErrTaskPreparation, err)
		}
		r.prepared = &pod
		if r.afterPrepare != nil {
			r.afterPrepare()
			if err := ctx.Err(); err != nil {
				return runtime.Locator{}, err
			}
		}
		if spec.CheckProcessStart != nil {
			if err := spec.CheckProcessStart(ctx); err != nil {
				return runtime.Locator{}, runtime.NoProcessStarted(err)
			}
		}
		r.replaced = true
		r.Runtime.ScriptSpawn(fake.SpawnResult{Locator: pod})
	}
	return r.Runtime.Spawn(ctx, spec)
}

type nativeProductionLaunchDispatch struct {
	dispatch.Client
	dispatch.TaskIssueClient
	team      string
	placement report.Placement
	snapshot  dispatch.WorkflowSnapshot
}

func (d *nativeProductionLaunchDispatch) WorkflowSnapshot(_ context.Context, issue string) (dispatch.WorkflowSnapshot, error) {
	if issue != d.snapshot.Issue {
		return dispatch.WorkflowSnapshot{}, fmt.Errorf("read workflow of %s, want %s", issue, d.snapshot.Issue)
	}
	return d.snapshot, nil
}

func (d *nativeProductionLaunchDispatch) ConfirmTaskLaunch(_ context.Context, issue, attempt string, number uint64, binding report.Binding) (report.Confirmation, error) {
	if issue != custodyTestIssue || attempt != custodyTestAttempt || number != 1 || binding.TeamRun != d.team ||
		binding.BindingID == "" || binding.ReadinessRevision != 6 || binding.Session != "" ||
		binding.Repository != "" && binding.Repository != d.placement.Repository ||
		binding.PullRequest != 0 && binding.PullRequest != d.placement.PullRequest ||
		binding.Revision != "" && binding.Revision != d.placement.Revision {
		return report.Confirmation{}, fmt.Errorf("confirmation did not name the exact fresh production launch: %+v", binding)
	}
	return report.Confirmation{Placement: &d.placement}, nil
}

type heldRoundStart struct {
	w        *workflowRuntime
	r        *issueRig
	st       *store.Store
	pods     *heldTaskStartRuntime
	m        *supervise.Machine
	held     store.SavedTaskLaunch
	task     string
	round    string
	offered  chan error
	asked    chan supervise.Claim
	snapshot dispatch.WorkflowSnapshot
	slot     dispatch.WorkflowTaskSlot
	client   *nativeProductionLaunchDispatch
}

func startHeldForItsPodsRound(t *testing.T) *heldRoundStart {
	t.Helper()
	h := startHeldForItsPod(t)
	if err := h.m.Handle(t.Context(), supervise.PodUpdateOpen{Claim: h.held.Claim, Round: h.round, Reasons: "built without the task's slot"}); err != nil {
		t.Fatalf("open update round %s on the held claim %s: %v", h.round, h.held.Claim, err)
	}
	if c := h.m.View().Claim; c.UpdateRound != h.round {
		t.Fatalf("premise: the held claim %s is in update round %q, want %s", h.held.Claim, c.UpdateRound, h.round)
	}
	return h
}

func startHeldForItsPod(t *testing.T) *heldRoundStart {
	t.Helper()
	ctx := t.Context()
	const repo, model, task = "acme/widgets", "first/first-model", "generated/build/1/default/first"
	st := taskCustodyTestStore(t)
	r := newIssueRig(t)
	r.sup.store, r.sup.deps.Store = st, st
	pods := &heldTaskStartRuntime{Runtime: r.rt, held: true}
	r.sup.deps.Runtime = pods
	r.sup.deps.TaskClaim, r.sup.deps.TaskProcessHeld = st.HasTaskClaim, st.TaskProcessHeld
	stateDir := t.TempDir()
	composer, err := prompts.New(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	r.sup.deps.Specs = specs{stateDir: stateDir, project: r.project, prompts: composer, models: []string{model}}
	if _, err := st.OpenTreeLifecycle(ctx, r.project, custodyTestIssue, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatal(err)
	}
	take, err := st.ReserveTaskTake(ctx, custodyTestIssue, task, 5)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
		t.Fatal(err)
	}
	definition := dispatch.WorkflowTask{ID: task, Role: "implementer", Repository: repo, Model: model}
	attempt := dispatch.WorkflowAttempt{ID: custodyTestAttempt, TaskKey: task, TeamRun: take.TeamRun, Definition: definition, Current: true}
	slot := dispatch.WorkflowTaskSlot{ID: task, Key: task, TeamRun: take.TeamRun, Attempt: custodyTestAttempt, ReadinessRevision: 6, LaunchReady: true}
	snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true, Status: "in_progress", Labeled: true,
		Attempts: []dispatch.WorkflowAttempt{attempt}, Tasks: []dispatch.WorkflowTaskSlot{slot}, Revision: slot.ReadinessRevision}
	if _, err := st.Pool().Exec(ctx, "update issues set last_dispatch_seq = $2 where key = $1", custodyTestIssue, snapshot.Revision); err != nil {
		t.Fatal(err)
	}
	place := report.Placement{Workspace: "issue", PlaceKey: custodyTestIssue, Repository: repo}
	client := &nativeProductionLaunchDispatch{team: take.TeamRun, placement: place, snapshot: snapshot}
	w := &workflowRuntime{pool: st.Pool(), bootStore: st, records: record.NewStore(), dispatch: client, dispatchProject: "LEGION", projectID: r.project,
		outbox: &outbox{supervisor: r.sup}, log: quietLogger(), issueReconcileWake: make(chan struct{}, 1), life: ctx}
	offered := make(chan error, 4)
	w.taskIssues, err = newTaskIssueQueue(w, client, func(ctx context.Context, read dispatch.WorkflowSnapshot) error {
		err := w.launchSelectedTask(ctx, read, read.Tasks[0])
		offered <- err
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	asked := make(chan supervise.Claim, 4)
	r.sup.deps.TaskStartDue = func(c supervise.Claim, passed func()) {
		asked <- c
		w.taskStartDue(c, passed)
	}

	if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil {
		t.Fatalf("the start held for its pod's round: %v", err)
	}
	held, found, err := st.LatestTaskLaunch(ctx, custodyTestIssue, task, custodyTestAttempt)
	if err != nil || !found || held.ProcessLocator != nil {
		t.Fatalf("the held launch = %+v, found=%t, err=%v; want one reserved with no process", held, found, err)
	}
	m, unpin, found, err := w.outbox.supervisor.MachineOf(ctx, held.Claim)
	if err != nil || !found {
		t.Fatalf("read the held claim %s: found=%t err=%v", held.Claim, found, err)
	}
	t.Cleanup(unpin)
	first := m.View().Claim
	if first.State != supervise.StateQueued || first.Locator != nil || first.Budgets.LaunchFailures != 0 ||
		first.AwaitsPod == nil || first.AwaitsPod.Sandbox == nil || first.AwaitsPod.Sandbox.PodUID != oldProductionPod {
		t.Fatalf("premise: the start of task %s did not wait, uncharged, for pod %s: %+v", task, oldProductionPod, first)
	}
	return &heldRoundStart{w: w, r: r, st: st, pods: pods, m: m, held: held, task: task, round: "pod:" + oldProductionPod, offered: offered, asked: asked,
		snapshot: snapshot, slot: slot, client: client}
}

func TestANativeTaskStartHeldForItsPodsRoundIsNotReadWhileTheRoundIsOpen(t *testing.T) {
	t.Parallel()
	h := startHeldForItsPodsRound(t)
	if owes := h.w.taskIssues.owesRetry(); owes || len(h.asked) != 0 || len(h.offered) != 0 {
		t.Fatalf("while update round %s is open on claim %s, its held start of task %s owes a read again %t, asked for issue %s %d times and was read %d times; want none, since only the round's end lets the start go",
			h.round, h.held.Claim, h.task, owes, custodyTestIssue, len(h.asked), len(h.offered))
	}
}

func TestANativeTaskStartHeldForItsPodsRoundIsNotTriedAgainByAReadWhileTheRoundIsOpen(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	h := startHeldForItsPodsRound(t)
	before := h.m.View().Claim
	for read := range 3 {
		if err := h.w.launchSelectedTask(ctx, h.snapshot, h.slot); err != nil {
			t.Fatalf("read %d of issue %s while update round %s is open: %v", read+1, custodyTestIssue, h.round, err)
		}
	}
	after := h.m.View().Claim
	if after.Generation != before.Generation || after.State != supervise.StateQueued || after.UpdateRound != h.round ||
		after.Locator != nil || after.Budgets.LaunchFailures != 0 || after.AwaitsPod == nil || after.AwaitsPod.Sandbox == nil ||
		after.AwaitsPod.Sandbox.PodUID != oldProductionPod {
		t.Fatalf("three reads of issue %s while update round %s is open moved the held start of task %s from generation %d to %d, state %s, round %q, %d launch failures, awaiting pod %+v; want it held at generation %d, queued and uncharged for the round's end",
			custodyTestIssue, h.round, h.task, before.Generation, after.Generation, after.State, after.UpdateRound, after.Budgets.LaunchFailures, after.AwaitsPod, before.Generation)
	}
}

func TestANativeTaskStartHeldForItsPodsRoundIsReadOnceWhenTheRoundEnds(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	h := startHeldForItsPodsRound(t)
	h.pods.held = false
	if err := h.m.Handle(ctx, supervise.PodUpdateEnded{Claim: h.held.Claim, Round: h.round}); err != nil {
		t.Fatalf("end update round %s on the held claim %s: %v", h.round, h.held.Claim, err)
	}
	if err := testwait.Receive(t, "the end of the round to read the held task's issue again", h.offered); err != nil {
		t.Fatal(err)
	}
	launch, found, err := h.st.LatestTaskLaunch(ctx, custodyTestIssue, h.task, custodyTestAttempt)
	after := h.m.View().Claim
	if err != nil || !found || launch.TaskLaunch != h.held.TaskLaunch || launch.ProcessGeneration == 0 ||
		after.Locator == nil || after.AwaitsPod != nil || len(h.r.rt.CallsOf("Spawn")) != 1 {
		t.Fatalf("after round %s ended, the read again did not start the held launch: held %+v, next %+v (found=%t err=%v), claim %+v, spawns %d",
			h.round, h.held, launch, found, err, after, len(h.r.rt.CallsOf("Spawn")))
	}
	if owes := h.w.taskIssues.owesRetry(); len(h.asked) != 1 || len(h.offered) != 0 || owes {
		t.Fatalf("the end of round %s asked for issue %s %d times, %d more reads wait and a read again is owed %t; want one ask, one read and nothing owed",
			h.round, custodyTestIssue, len(h.asked), len(h.offered), owes)
	}
}

func TestANativeTaskStartHeldForAPodWhoseRoundItNeverJoinedIsReadWhenThatRoundEnds(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	h := startHeldForItsPod(t)
	h.pods.held = false
	s := supervision{supervisor: h.r.sup, runtime: h.r.sup.deps.Runtime}
	s.endPodUpdates(custodyTestIssue, nil, h.round)
	if err := testwait.Receive(t, "the end of the round over its pod to read the held task's issue again", h.offered); err != nil {
		t.Fatal(err)
	}
	after := h.m.View().Claim
	if after.Locator == nil || after.AwaitsPod != nil || len(h.r.rt.CallsOf("Spawn")) != 1 || len(h.asked) != 1 {
		t.Fatalf("after round %s over the pod it waited for ended, the held claim %s, never in that round, has process %+v, waits on pod %+v, after %d spawns and %d asks; want its issue read once and its task started",
			h.round, h.held.Claim, after.Locator, after.AwaitsPod, len(h.r.rt.CallsOf("Spawn")), len(h.asked))
	}
	if launch, found, err := h.st.LatestTaskLaunch(ctx, custodyTestIssue, h.task, custodyTestAttempt); err != nil || !found || launch.ProcessGeneration == 0 {
		t.Fatalf("the held launch after the round's end = %+v (found=%t err=%v), want it bound to a process", launch, found, err)
	}
}

func TestANativeTaskStartHeldForItsPodTakesNoEndOfARoundOverAnotherPod(t *testing.T) {
	t.Parallel()
	h := startHeldForItsPod(t)
	h.pods.held = false
	before := h.m.View().Claim
	const round = "pod:another-pod"
	s := supervision{supervisor: h.r.sup, runtime: h.r.sup.deps.Runtime}
	s.endPodUpdates(custodyTestIssue, nil, round)
	decided := make(chan struct{})
	h.r.sup.drained(h.held.Claim, decided)
	testwait.Receive(t, "the held claim to decide what the end of the other round posted to it", decided)
	after := h.m.View().Claim
	if after.Generation != before.Generation || after.State != supervise.StateQueued || after.Locator != nil || after.UpdateRound != "" ||
		after.AwaitsPod == nil || after.AwaitsPod.Sandbox == nil || after.AwaitsPod.Sandbox.PodUID != oldProductionPod ||
		len(h.asked) != 0 || len(h.offered) != 0 || len(h.r.rt.CallsOf("Spawn")) != 0 {
		t.Fatalf("the end of round %s, over a pod the held claim %s never waited on, left it at generation %d (was %d), state %s, process %+v, round %q, waiting on %+v, after %d asks, %d reads and %d spawns; want it held for pod %s as it was, and its issue not read",
			round, h.held.Claim, after.Generation, before.Generation, after.State, after.Locator, after.UpdateRound, after.AwaitsPod,
			len(h.asked), len(h.offered), len(h.r.rt.CallsOf("Spawn")), oldProductionPod)
	}
}

type heldTaskStartRuntime struct {
	*fake.Runtime
	held bool
}

func (r *heldTaskStartRuntime) Spawn(ctx context.Context, spec runtime.SpawnSpec) (runtime.Locator, error) {
	if r.held {
		pod := runtime.Locator{
			Claim: spec.Claim, Runtime: runtime.RuntimeSandbox,
			Incarnation: runtime.SandboxIncarnation(oldProductionPod, spec.Generation),
			Sandbox: &runtime.SandboxLocator{
				Namespace: "test", Name: "issue-sandbox", Container: runtime.IssuePodContainer,
				PodUID: oldProductionPod, Generation: spec.Generation,
			},
		}
		return runtime.Locator{}, runtime.NoProcessStarted(errors.Join(runtime.ErrTaskPodHeld, &runtime.AwaitingPodRound{Pod: pod, Reason: "built without the task's slot"}))
	}
	return r.Runtime.Spawn(ctx, spec)
}
