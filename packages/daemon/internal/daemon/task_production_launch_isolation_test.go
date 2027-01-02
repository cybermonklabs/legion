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
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

func TestNativeProductionLaunchLeavesReviewerWorkspaceUnread(t *testing.T) {
	t.Parallel()
	testNativeProductionLaunch(t, "", false)
}

func TestNativeProductionLaunchUsesTheConfirmedProtectedJoin(t *testing.T) {
	t.Parallel()
	testNativeProductionLaunch(t, "", true)
}

func TestNativeProductionLaunchRecoversAcrossItsClaimWrite(t *testing.T) {
	t.Parallel()
	for _, cut := range []string{"before_write", "after_write", "after_binding", "unmarked", "successor_bound_during_lookup"} {
		t.Run(cut, func(t *testing.T) { testNativeProductionLaunch(t, cut, false) })
	}
}

func TestANativeTaskKeepsItsPendingLaunchAcrossRestart(t *testing.T) {
	t.Parallel()
	t.Run("room", func(t *testing.T) { testNativeProductionLaunch(t, "native_room", false) })
	t.Run("no_room", func(t *testing.T) { testNativeProductionLaunch(t, "native_no_room", false) })
}

func testNativeProductionLaunch(t *testing.T, cut string, joined bool) {
	t.Helper()
	ctx := t.Context()
	nativeSlot := cut == "native_room" || cut == "native_no_room"
	availableActor := newProductionActor
	if cut == "native_room" {
		availableActor = oldProductionActor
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
	actors := &productionActorRuntime{Runtime: r.rt, startActor: availableActor}
	r.sup.deps.Runtime = actors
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
	actors.held = true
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
		actors.findErr = errors.New("the production launcher has not reported in the held reviewer actor")
		recovered, ok := restarted.Machine(held.Claim)
		if !ok {
			t.Fatal("the supervisor did not restore the production claim")
		}
		boot := supervision{supervisor: restarted, runtime: actors}
		if cut == "successor_bound_during_lookup" {
			actors.findErr = nil
			actors.duringFind = func() {
				released, err := recovered.ReleaseUnfinishedLaunch(ctx)
				if err != nil || !released {
					t.Fatalf("the other recovery did not requeue generation %d: released=%t error=%v", saved.Generation, released, err)
				}
				starting, interrupt := context.WithCancel(ctx)
				defer interrupt()
				actors.held = false
				actors.afterPrepare = interrupt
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
				current.State != supervise.StateLaunching || len(actors.finds) != 1 || actors.finds[0] != saved.Generation ||
				len(r.rt.CallsOf("Spawn")) != 1 {
				t.Fatalf("lookup of generation %d released or affected its bound successor: state=%s claim=%d binding=%+v lookups=%v lookupErr=%v readErr=%v",
					saved.Generation, current.State, current.Generation, latest, actors.finds, err, readErr)
			}
			return
		}
		if cut == "after_binding" || cut == "unmarked" {
			if !exact || !errors.Is(err, actors.findErr) || len(actors.finds) != 1 || actors.finds[0] != saved.Generation ||
				recovered.View().Claim.State != supervise.StateLaunching || len(r.rt.CallsOf("Spawn")) != 1 {
				t.Fatalf("%s must remain on the exact unavailable process lookup: exact=%t err=%v lookups=%v", cut, exact, err, actors.finds)
			}
			return
		}
		if err != nil || !exact || recovered.View().Claim.State != supervise.StateQueued || len(actors.finds) != 0 {
			t.Fatalf("unbound production must recover its own reservation: exact=%t state=%s err=%v lookups=%v",
				exact, recovered.View().Claim.State, err, actors.finds)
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
	if first.State != supervise.StateQueued || first.Locator != nil || first.Budgets.LaunchFailures != 0 {
		t.Fatalf("the held task did not wait for its selected actor without charging a start: %+v", first)
	}
	if waitClock != nil {
		waitClock.advance(time.Second)
		if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil {
			t.Fatalf("retry the same native task while its actor still lacks the slot: %v", err)
		}
		if again := m.View().Claim; again.State != supervise.StateQueued || again.Locator != nil || len(r.rt.CallsOf("Spawn")) != 1 {
			t.Fatalf("retry of the held task started a process: initial %+v, retried %+v", first, again)
		}
	}
	if fault == nil {
		// The actor that refused the start still holds its slot, so each reoffered read of the task tries the
		// start again and starts nothing; once the actor has room, the next read starts the tester there.
		tried := 2
		w.taskIssues.retry(ctx)
		if err := testwait.Receive(t, "the native retry queue to reoffer the held production attempt", offered); err != nil {
			t.Fatal(err)
		}
		if actors.podStarts != tried || m.View().Claim.State != supervise.StateQueued {
			t.Fatalf("a read while the refusing actor holds its slot tried %d production starts in all, want %d; claim %+v",
				actors.podStarts, tried, m.View().Claim)
		}
	}

	if !w.taskIssues.owesRetry() {
		t.Fatal("the held native start did not schedule a bounded workflow reoffer")
	}
	actors.held = false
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
		launch.ProcessGeneration != current.Generation ||
		actors.prepared == nil || !reflect.DeepEqual(launch.ProcessLocator, actors.prepared) ||
		!reflect.DeepEqual(current.Locator, actors.prepared) {
		t.Fatalf("retry changed the selected launch: held %+v, next %+v", held, launch)
	}
	spawns := r.rt.CallsOf("Spawn")
	if len(spawns) != 2 || spawns[1].Spec.Claim != launch.Claim || spawns[1].Spec.Role != claim.RoleTester ||
		spawns[1].Spec.Generation != launch.ProcessGeneration || spawns[1].Spec.Model != model ||
		spawns[1].Spec.ReviewHead != merge || spawns[1].Spec.Repository.String() != repo {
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

const oldProductionActor = "review-actor"
const newProductionActor = "updated-actor"

// productionActorRuntime holds the tester's start while held, as an actor runtime holds a task whose
// selected team actor or role slot is unavailable (runtime/actors spawn, runtime.ErrTaskPodHeld).
type productionActorRuntime struct {
	*fake.Runtime
	held         bool
	startActor   string
	prepared     *runtime.Locator
	podStarts    int
	findErr      error
	finds        []uint64
	duringFind   func()
	afterPrepare func()
}

func (*productionActorRuntime) TaskPodPlacement(context.Context, string, claim.Agent, claim.Role) (string, runtime.PodLack, error) {
	return "", runtime.PodLack{}, errors.New("the local task must not request an outside slot")
}

func (r *productionActorRuntime) FindTaskProcess(ctx context.Context, worker claim.Token, generation uint64) (runtime.Locator, bool, error) {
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

func (r *productionActorRuntime) Spawn(ctx context.Context, spec runtime.SpawnSpec) (runtime.Locator, error) {
	if spec.Role == claim.RoleTester {
		r.podStarts++
		if r.held {
			return runtime.Locator{}, errors.Join(runtime.ErrTaskPodHeld, errors.New("the selected actor has no room for the tester"))
		}
		at := actorLocator(spec.Claim, custodyTestIssue, r.startActor, claim.RoleTester)
		at.Incarnation, at.Actor.RoleGeneration = runtime.ActorIncarnation(r.startActor, spec.Generation), spec.Generation
		if spec.PrepareTaskPodStart == nil {
			return runtime.Locator{}, errors.New("the production launch has no preparation at the selected actor")
		}
		if err := spec.PrepareTaskPodStart(ctx, *at); err != nil {
			return runtime.Locator{}, errors.Join(runtime.ErrTaskPreparation, err)
		}
		r.prepared = at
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
		r.Runtime.ScriptSpawn(fake.SpawnResult{Locator: *at})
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
