package daemon

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

const podUpdateTask = "build"

func (r *podUpdateRig) readiesAsTheBootBinds() {
	r.sup.OnDurableState(podUpdateWorkflow(r.pool, r.records, r.clock, r.log).claimDurableState)
}

func aWorkerWithItsPhasesTask(t *testing.T) (*podUpdateRig, string) {
	t.Helper()
	return aWorkerWithItsLegacyPhaseTask(t, true)
}

func aWorkerWithItsLegacyPhaseTask(t *testing.T, resume bool) (*podUpdateRig, string) {
	t.Helper()
	rig := aSilentPhaseWorker(t)
	rig.readiesAsTheBootBinds()
	worker := claim.RoleImplementer
	task := resumeTaskOf(t, rig.pool, rig.engine, podUpdateIssue)
	run := roleEntryRun(t, rig.pool, podUpdateIssue, worker)
	start := record.SuperviseRequest{Op: "start", Tree: podUpdateIssue, Role: worker, Generation: 1,
		Claim: run.Claim, PlanTask: run.Ref.Task().String(),
		Phase: phase.Implementing, Task: task, Entry: silenceEntry, ResumeTask: resume, ResendEntry: true}
	if err := store.Transact(rig.ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		stored, err := rig.records.Plan(ctx, tx, podUpdateIssue, run.Ref.Generation())
		if err != nil {
			return err
		}
		step, _ := record.StepAt(stored.Steps[run.Ref.Task().String()], run.Ref.Place().TaskPlace())
		start.Agent = step.PlanAgent().ID()
		row := mustOutboxRow(t, podUpdateIssue, start, rig.clock.Now())
		return rig.records.EnqueueStart(ctx, tx, row)
	}); err != nil {
		t.Fatalf("queue the phase assignment: %v", err)
	}
	rig.drain()
	conn := rig.workers[worker]
	testwait.Eventually(t, "the worker's phase task to reach its connection", func() bool { return len(conn.Prompts()) == 1 })
	rig.awaitClaim(worker, "the task to be acknowledged", func(c supervise.Claim) bool {
		return c.Pending != nil && !c.Pending.DeliveredAt.IsZero()
	})
	return rig, task
}

type podUpdateTaskDispatch struct {
	dispatch.Client
	dispatch.TaskWorkflowClient
	dispatch.RunReports
	store     *store.Store
	team      string
	placement report.Placement
	confirmed map[uint64]report.Binding
	retired   []uint64
}

func (d *podUpdateTaskDispatch) launch(number uint64) claim.TaskLaunch {
	return claim.TaskLaunch{Issue: podUpdateIssue, Task: podUpdateTask, Attempt: custodyTestAttempt, Launch: number}
}

func (d *podUpdateTaskDispatch) ConfirmTaskLaunch(ctx context.Context, issue, attempt string, number uint64, binding report.Binding) (report.Confirmation, error) {
	l, err := d.store.ReadTaskLaunch(ctx, d.launch(number), d.team)
	if err != nil || issue != podUpdateIssue || attempt != custodyTestAttempt || binding.TeamRun != d.team ||
		binding.BindingID != l.BindingID || l.EndedAt != nil || number > 1 && !slices.Contains(d.retired, number-1) {
		return report.Confirmation{}, fmt.Errorf("unexpected confirmation of launch %d of %s/%s: binding=%+v launch=%+v retired=%v err=%v",
			number, issue, attempt, binding, l, d.retired, err)
	}
	d.confirmed[number] = binding
	return report.Confirmation{Placement: &d.placement}, nil
}

func (d *podUpdateTaskDispatch) RetireReportLaunch(ctx context.Context, issue, attempt string, number uint64) (report.Retirement, error) {
	l, err := d.store.ReadTaskLaunch(ctx, d.launch(number), d.team)
	if err != nil || issue != podUpdateIssue || attempt != custodyTestAttempt || l.EndedAt == nil || l.BindingID != d.confirmed[number].BindingID {
		return report.Retirement{}, fmt.Errorf("retirement of launch %d of %s/%s has no matching durable end: launch=%+v err=%v", number, issue, attempt, l, err)
	}
	d.retired = append(d.retired, number)
	return report.Retirement{}, nil
}

type podUpdateTaskRig struct {
	*podUpdateRig
	client   *podUpdateTaskDispatch
	workflow *workflowRuntime
	snapshot dispatch.WorkflowSnapshot
	slot     dispatch.WorkflowTaskSlot
}

func (r *podUpdateTaskRig) reconcile(stage string) {
	r.t.Helper()
	if err := r.workflow.launchSelectedTask(r.ctx, r.snapshot, r.slot); err != nil {
		r.t.Fatalf("%s: %v", stage, err)
	}
}

func (r *podUpdateTaskRig) latest() store.SavedTaskLaunch {
	r.t.Helper()
	l, found, err := r.st.LatestTaskLaunch(r.ctx, podUpdateIssue, podUpdateTask, custodyTestAttempt)
	if err != nil || !found {
		r.t.Fatalf("read the task's latest launch: found=%t err=%v", found, err)
	}
	return l
}

func (r *podUpdateTaskRig) boundAndGiven(number uint64) *supervise.Delivery {
	r.t.Helper()
	worker := claim.RoleImplementer
	r.snapshot.Attempts[0].Launches = append(r.snapshot.Attempts[0].Launches, dispatch.WorkflowLaunch{Number: number, Placement: &r.client.placement})
	r.reconcile(fmt.Sprintf("bind launch %d to its ready process", number))
	given := r.awaitClaim(worker, fmt.Sprintf("the task of launch %d to be acknowledged", number), func(c supervise.Claim) bool {
		return c.Pending != nil && !c.Pending.DeliveredAt.IsZero()
	})
	if l := r.latest(); l.Launch != number || l.EndedAt != nil || l.ProcessGeneration != given.Generation || l.Session != given.Session ||
		given.Pending.ID != l.BindingID || given.Pending.TaskLaunch == nil || *given.Pending.TaskLaunch != l.TaskLaunch {
		r.t.Fatalf("the worker of session %q at generation %d holds %+v, want the task of launch %d under its binding: %+v",
			given.Session, given.Generation, given.Pending, number, l)
	}
	return given.Pending
}

func aWorkerWithItsLaunchedTask(t *testing.T) (*podUpdateTaskRig, string) {
	t.Helper()
	rig := newPodUpdateRig(t)
	rig.readiesAsTheBootBinds()
	worker := claim.RoleImplementer
	token := mustClaimToken(t, podUpdateIssue, worker)
	rig.tokens[worker], rig.workers[worker] = token, fake.NewConn()
	rig.conns.Register(token, rig.workers[worker])
	rig.rt.ScriptPodRepository(token, podUpdateRepo)
	locator := podUpdateLocator(token, podUpdateIssue, podUpdatePod)
	locator.Sandbox.Name = sandbox.SandboxName(token)
	rig.rt.ScriptSpawn(fake.SpawnResult{Locator: *locator})
	launched := selectedPodUpdateTask(t, rig)
	launched.reconcile("start the task's first process")
	if l := launched.latest(); l.Launch != 1 || l.Claim != token || l.ProcessGeneration == 0 || len(rig.rt.CallsOf("Spawn")) != 1 {
		t.Fatalf("the first launch is %+v after %d spawns, want launch 1 with the implementer's one process", l, len(rig.rt.CallsOf("Spawn")))
	}
	_, unpin, found, err := rig.sup.MachineOf(rig.ctx, token)
	if err != nil || !found {
		t.Fatalf("load the implementer's machine: found=%t err=%v", found, err)
	}
	t.Cleanup(unpin)
	rig.registerInto(worker, podUpdatePod)
	return launched, launched.boundAndGiven(1).Task
}

func selectedPodUpdateTask(t *testing.T, rig *podUpdateRig) *podUpdateTaskRig {
	t.Helper()
	rig.sup.deps.TaskClaim, rig.sup.deps.TaskProcessHeld = rig.st.HasTaskClaim, rig.st.TaskProcessHeld
	const worker = claim.RoleImplementer

	take, err := rig.st.ReserveTaskTake(rig.ctx, podUpdateIssue, podUpdateTask, 5)
	if err != nil {
		t.Fatalf("reserve the task: %v", err)
	}
	if err := rig.st.RecordTaskTake(rig.ctx, take, custodyTestAttempt); err != nil {
		t.Fatalf("record the taken task: %v", err)
	}
	client := &podUpdateTaskDispatch{store: rig.st, team: take.TeamRun, confirmed: map[uint64]report.Binding{},
		placement: report.Placement{Workspace: "issue", PlaceKey: podUpdateIssue, Repository: podUpdateRepo}}
	return &podUpdateTaskRig{podUpdateRig: rig, client: client,
		workflow: &workflowRuntime{pool: rig.pool, bootStore: rig.st, dispatch: client, dispatchProject: "LEGION", projectID: podUpdateProject,
			outbox: &outbox{supervisor: rig.sup}},
		snapshot: dispatch.WorkflowSnapshot{Issue: podUpdateIssue, Project: "LEGION", Open: true,
			Attempts: []dispatch.WorkflowAttempt{{ID: custodyTestAttempt, TaskKey: podUpdateTask, TeamRun: take.TeamRun, Current: true,
				Definition: dispatch.WorkflowTask{ID: podUpdateTask, Role: string(worker), Agent: string(worker), Repository: podUpdateRepo}}}},
		slot: dispatch.WorkflowTaskSlot{Key: podUpdateTask, TeamRun: take.TeamRun, Attempt: custodyTestAttempt, LaunchReady: true, ReadinessRevision: 6}}
}

func (r *podUpdateRig) readyGivenNoStart() {
	r.t.Helper()
	var lines []map[string]any
	testwait.Eventually(r.t, "the engine to take the replacement's ready", func() bool {
		lines = loggedMessages(r.t, r.logs.String(), workflow.ReadyNoTaskLine)
		return len(lines) != 0
	})
	if len(lines) != 1 || lines[0]["role"] != string(claim.RoleImplementer) || lines[0]["reason"] != workflow.ReadyNoTaskTaskSynchronized {
		r.t.Fatalf("the replacement's ready was taken as %+v, want once, for the implementer, with no task because %q", lines, workflow.ReadyNoTaskTaskSynchronized)
	}
	if starts := r.starts(); len(starts) != 0 {
		r.t.Fatalf("the replacement's ready queued the starts %+v, want none", starts)
	}
	if held := r.claimOf(claim.RoleImplementer).Pending; held != nil {
		r.t.Fatalf("the replacement holds %+v, want no task from its ready", held)
	}
}

func (r *podUpdateRig) answersInsideItsTask(role claim.Role, open func()) {
	r.t.Helper()
	token := r.tokens[role]
	delivery := r.workers[role].Prompts()[0].DeliveryID
	r.handle(role, supervise.StreamTurnStart{Claim: token})
	r.awaitClaim(role, "the turn to take the task", func(c supervise.Claim) bool {
		return c.Pending != nil && !c.Pending.ConfirmedAt.IsZero()
	})
	open()
	r.tick()
	r.awaitRound(role, podUpdateRound)
	r.signal(role, "a1b2c3d")
	r.handle(role, supervise.StreamTurnEnd{Claim: token})
	r.handle(role, supervise.StreamPromptResult{Claim: token, DeliveryID: delivery, AgentInvoked: true, Status: "completed"})
	r.awaitClaim(role, "the turn's end to retire the task", func(c supervise.Claim) bool {
		return c.Pending == nil && c.State != supervise.StateWorking
	})
	if c := r.claimOf(role); c.CompletedPhase.Session != "" {
		r.t.Fatalf("the update answer recorded completed phase work: %+v", c.CompletedPhase)
	}
}

func (r *podUpdateRig) replacedAndBack(role claim.Role) {
	r.t.Helper()
	r.roundEndsWithItsPod(role)
	r.displacedInto(role, podUpdateReplacementPod)
}

func (r *podUpdateRig) roundEndsWithItsPod(role claim.Role) {
	r.t.Helper()
	r.awaitReplacement(1, "once the worker had answered")
	r.awaitSwept(role, "its round to end with the pod", func(c supervise.Claim) bool { return c.UpdateRound == "" })
	r.reportsNothingRunning(role)
}

func TestPodUpdateKeepsTheRetainedLegacyTaskBetweenTurns(t *testing.T) {
	t.Parallel()
	rig, _ := aWorkerWithItsLegacyPhaseTask(t, false)
	worker := claim.RoleImplementer
	token := rig.tokens[worker]
	if pending := rig.claimOf(worker).Pending; pending == nil || pending.TaskLaunch != nil || pending.Entry != silenceEntry {
		t.Fatalf("the worker has delivery %+v, want legacy entry %d", pending, silenceEntry)
	}
	rig.answersInsideItsTask(worker, func() { rig.drifts(podUpdateDrift) })
	c := rig.claimOf(worker)
	run, err := store.ReadOnly(rig.ctx, rig.pool, "read the retained run after the turn", func(ctx context.Context, tx pgx.Tx) (record.Run, error) {
		run, _, err := rig.records.RunOfClaim(ctx, tx, podUpdateIssue, c.ServingRun(), token)
		return run, err
	})
	if err != nil || run.Mark != record.RunOpen || run.Role != worker || run.Entry.Entry != silenceEntry ||
		c.ServingEntry(worker) != silenceEntry || !runsInItsPod(c) || podOf(c.Locator) != podUpdatePod {
		t.Fatalf("run %+v, error %v, claim %+v: want a live worker serving the retained legacy entry %d", run, err, c, silenceEntry)
	}

	rig.clockAt(podUpdateStart.Add(podUpdateGrace + time.Minute))
	rig.reportsNothingRunning(worker)
	rig.sweepSettled()
	if n := len(rig.replacements()); n != 0 {
		t.Fatalf("the due round replaced pod %s %d time(s) while the retained unfinished task %s at legacy entry %d was still served by %s between turns",
			podUpdatePod, n, run.Ref.Task().String(), silenceEntry, token)
	}
	held := heldLines(t, rig)
	if len(held) == 0 {
		t.Fatalf("the due round did not record a hold for the retained unfinished task %s at legacy entry %d", run.Ref.Task().String(), silenceEntry)
	}
	wantField(t, held[len(held)-1], "unfinishedTask", worker)

	if err := store.Transact(rig.ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, ended, err := rig.records.EndRun(ctx, tx, run.Ref, "")
		if err == nil && !ended {
			return fmt.Errorf("the retained run of %s was already ended", token)
		}
		return err
	}); err != nil {
		t.Fatalf("account for the retained task: %v", err)
	}
	rig.sweepSettled()
	if n := len(rig.replacements()); n != 1 {
		t.Fatalf("the due round replaced the pod %d time(s) after the retained task ended, want once", n)
	}
}

func TestAnImportedLegacyTaskReleasesItsDuePodAfterTheDispatchReceipt(t *testing.T) {
	t.Parallel()
	const worker = claim.RoleImplementer
	rig, _ := aWorkerWithItsLegacyPhaseTask(t, false)
	rig.answersInsideItsTask(worker, func() { rig.drifts(podUpdateDrift) })
	c := rig.claimOf(worker)
	team, err := store.ReserveImportedTaskTeam(rig.ctx, rig.pool, c.Issue)
	if err != nil {
		t.Fatal(err)
	}
	readLegacy := func() record.Run {
		t.Helper()
		run, err := store.ReadOnly(rig.ctx, rig.pool, "read the legacy run of the imported task", func(ctx context.Context, tx pgx.Tx) (record.Run, error) {
			run, _, err := rig.records.RunOfEntry(ctx, tx, c.Issue, c.ServingGeneration, c.Token, worker, c.ServedEntry)
			return run, err
		})
		if err != nil || run.Mark != record.RunOpen {
			t.Fatalf("retained legacy entry %d = %+v, %v; want its original open row", c.ServedEntry, run, err)
		}
		return run
	}
	original := readLegacy()
	if original.Kept.ID == "" {
		t.Fatal("the retained run has no identity for its imported attempt")
	}
	launch := claim.TaskLaunch{Issue: c.Issue, Task: "imported-implementation", Attempt: original.Kept.ID, Launch: c.Generation}
	bound := store.ImportedTaskProcess{TaskLaunch: launch,
		TaskLaunchProof: claim.TaskLaunchProof{TeamRun: team, BindingID: "c584cd58-3e8d-4696-94f7-0b83e8616392"},
		Claim:           string(c.Token), Session: c.Session, Generation: c.Generation}
	if _, err := rig.pool.Exec(rig.ctx, `insert into task_workflow_imports (issue, project, import_id, generation, tasks, legacy, payload)
		values ($1, 'LEGION', $2, $3, '[]', '{}', '{}')`, c.Issue, bootStoreImportID, c.ServingGeneration); err != nil {
		t.Fatal(err)
	}
	if err := store.CompleteTaskWorkflowImport(rig.ctx, rig.pool, c.Issue, bootStoreImportID, []byte(`{}`), []store.ImportedTaskProcess{bound}); err != nil {
		t.Fatal(err)
	}
	ends := &taskEnds{}
	rig.s.plan.taskEnds = ends
	workflow := &workflowRuntime{bootStore: rig.st, taskEnds: ends, outbox: &outbox{supervisor: rig.sup}}
	snapshot := dispatch.WorkflowSnapshot{Issue: c.Issue, Project: "LEGION", Open: true,
		Attempts: []dispatch.WorkflowAttempt{{ID: launch.Attempt, TaskKey: launch.Task, TeamRun: bound.TeamRun, Current: true}}}
	rig.clockAt(podUpdateStart.Add(72 * time.Hour))
	rig.reportsNothingRunning(worker)
	rig.sweepSettled()
	if len(rig.replacements()) != 0 {
		t.Fatal("a due round took the imported worker's pod before its task state was read")
	}
	if err := workflow.settleTaskDeliveries(rig.ctx, snapshot); err != nil {
		t.Fatal(err)
	}
	if !ends.boundOpen(c) {
		t.Fatal("Dispatch's open imported attempt was not bound to the worker")
	}
	rig.sweepSettled()
	if len(rig.replacements()) != 0 {
		t.Fatal("a due round took the imported worker's pod before its Dispatch report")
	}
	snapshot.Attempts[0].Report = &report.Receipt{ID: "report", Issue: c.Issue, Run: launch.Attempt, Launch: launch.Launch,
		Session: c.Session, Status: report.Accepted}
	if err := workflow.settleTaskDeliveries(rig.ctx, snapshot); err != nil {
		t.Fatal(err)
	}
	readLegacy()
	unbegun := store.SavedTaskLaunch{Claim: c.Token, Session: c.Session, ProcessGeneration: c.Generation}
	unbegun.TaskLaunch = claim.TaskLaunch{Issue: c.Issue, Task: podUpdateTask, Attempt: custodyTestAttempt, Launch: 1}
	withNext := snapshot
	withNext.Attempts = append(slices.Clone(snapshot.Attempts), dispatch.WorkflowAttempt{
		ID: unbegun.Attempt, TaskKey: unbegun.Task, TeamRun: bound.TeamRun, Current: true})
	ends.read(withNext, []store.SavedTaskLaunch{unbegun})
	if !ends.boundOpen(c) {
		t.Fatal("the next task does not exercise an open, unbegun launch on the same process")
	}
	rig.sweepSettled()
	if got := len(rig.replacements()); got != 1 {
		t.Fatalf("the due round replaced the pod %d times after Dispatch accepted the imported task's report, want one while the legacy row still stands open", got)
	}
	rig.awaitSwept(worker, "the imported worker's round to end with the replaced pod", func(c supervise.Claim) bool { return c.UpdateRound == "" })
	rig.reportsNothingRunning(worker)
	next := selectedPodUpdateTask(t, rig)
	next.snapshot.Attempts = append(next.snapshot.Attempts, snapshot.Attempts...)
	rig.rt.ScriptPodLost(podUpdatePod)
	nextProcess := rig.nextPodUpdateLocator(worker, podUpdateReplacementPod)
	nextProcess.Sandbox.Name = sandbox.SandboxName(c.Token)
	rig.displacedFor(worker, nextProcess)
	next.reconcile("start the worker's next Dispatch task after its pod round")
	rig.registerInto(worker, podUpdateReplacementPod)
	if notice := rig.claimOf(worker).Pending; notice != nil && notice.Relaunch() && notice.TaskLaunch == nil {
		testwait.Eventually(t, "the worker to be sent its relaunch notice", func() bool { return len(rig.workers[worker].Prompts()) == 1 })
		rig.handle(worker, supervise.StreamTurnStart{Claim: c.Token, DeliveryID: notice.ID})
		rig.handle(worker, supervise.StreamTurnEnd{Claim: c.Token})
		rig.handle(worker, supervise.StreamPromptResult{Claim: c.Token, DeliveryID: notice.ID, AgentInvoked: true, Status: "completed"})
		rig.awaitClaim(worker, "the notice to retire", func(c supervise.Claim) bool { return c.Pending == nil })
	}
	next.boundAndGiven(1)
}

func TestAReplacedPhaseWorkerGetsItsUnfinishedTaskOnceWhenItsNewProcessIsReady(t *testing.T) {
	t.Parallel()
	rig, task := aWorkerWithItsLaunchedTask(t)
	worker := claim.RoleImplementer
	token := rig.tokens[worker]
	first := rig.latest()
	rig.handle(worker, supervise.StreamTurnStart{Claim: token, DeliveryID: first.BindingID})
	rig.awaitClaim(worker, "the turn to take the task", func(c supervise.Claim) bool {
		return c.Pending != nil && !c.Pending.ConfirmedAt.IsZero()
	})
	rig.drifts(podUpdateDrift)
	rig.tick()
	rig.awaitRound(worker, podUpdateRound)
	rig.signal(worker, "a1b2c3d")
	rig.handle(worker, supervise.StreamTurnEnd{Claim: token})
	rig.handle(worker, supervise.StreamPromptResult{Claim: token, DeliveryID: first.BindingID, AgentInvoked: true, Status: "completed"})
	rig.awaitClaim(worker, "the turn's end to leave the launch's task owed", func(c supervise.Claim) bool {
		return c.State != supervise.StateWorking && c.Pending != nil && c.Pending.ID == first.BindingID
	})
	if c := rig.claimOf(worker); c.CompletedPhase.Session != "" {
		t.Fatalf("the update answer recorded completed phase work: %+v", c.CompletedPhase)
	}

	// The worker began its task and has not finished it, so its pod stays between turns, and no time
	// ends that hold.
	for _, at := range []time.Duration{time.Minute, podUpdateGrace + time.Minute, 24 * time.Hour} {
		rig.clockAt(podUpdateStart.Add(at))
		rig.sweepSettled()
		if n := len(rig.replacements()); n != 0 {
			t.Fatalf("at %s the pod was replaced %d times while the worker's started task was unfinished", rig.clock.Now(), n)
		}
	}
	held := loggedLines(t, rig.logs.String(), backgroundWaitLine)
	if len(held) == 0 {
		t.Fatal("the sweeps logged no hold of the pod, want each to name the worker's unfinished task")
	}
	wantField(t, held[len(held)-1], "unfinishedTask", worker)

	// The pod goes another way; the new process gets the unfinished task once.
	rig.podGone()
	rig.awaitSwept(worker, "its round to end with the pod", func(c supervise.Claim) bool { return c.UpdateRound == "" })
	rig.reportsNothingRunning(worker)
	next := podUpdateLocator(token, podUpdateIssue, podUpdateReplacementPod)
	next.Sandbox.Name = sandbox.SandboxName(token)
	next.Sandbox.Generation = first.ProcessGeneration + 1
	next.Incarnation = runtime.SandboxIncarnation(podUpdateReplacementPod, next.Sandbox.Generation)
	rig.displacedFor(worker, next)
	if l := rig.latest(); l.Launch != 1 || len(rig.rt.CallsOf("Resume")) != 0 {
		t.Fatalf("the displacement left launch %d and %d resumed processes, want both left to the task workflow", l.Launch, len(rig.rt.CallsOf("Resume")))
	}
	if err := rig.workflow.launchSelectedTask(rig.ctx, rig.snapshot, rig.slot); !errors.Is(err, supervise.ErrLaunchWaits) {
		t.Fatalf("a drift report alone must hold the next launch, got %v", err)
	}
	if resumed := len(rig.rt.CallsOf("Resume")); resumed != 0 {
		t.Fatalf("resumed %d processes without proof of the first pod's loss", resumed)
	}
	rig.snapshot.Attempts[0].Launches[0].Retired = slices.Contains(rig.client.retired, first.Launch)
	rig.rt.ScriptPodLost(podUpdatePod)
	rig.reconcile("resume the unfinished task after the first pod's loss")
	second := rig.latest()
	if second.Launch != 2 || second.Claim != token || second.BindingID == first.BindingID || second.ProcessGeneration != next.Sandbox.Generation ||
		len(rig.rt.CallsOf("Resume")) != 1 || !slices.Equal(rig.client.retired, []uint64{1}) {
		t.Fatalf("after the replacement the launch is %+v, with %d resumed processes and the retired launches %v; want launch 2 with one new process and launch 1 retired",
			second, len(rig.rt.CallsOf("Resume")), rig.client.retired)
	}
	rig.registerInto(worker, podUpdateReplacementPod)
	conn := rig.workers[worker]
	if notice := rig.claimOf(worker).Pending; notice != nil && notice.Relaunch() && notice.TaskLaunch == nil {
		testwait.Eventually(t, "the new process to be sent the notice of its relaunch", func() bool { return len(conn.Prompts()) == 1 })
		rig.handle(worker, supervise.StreamTurnStart{Claim: token, DeliveryID: notice.ID})
		rig.handle(worker, supervise.StreamTurnEnd{Claim: token})
		rig.handle(worker, supervise.StreamPromptResult{Claim: token, DeliveryID: notice.ID, AgentInvoked: true, Status: "completed"})
		rig.awaitClaim(worker, "the notice to retire", func(c supervise.Claim) bool { return c.Pending == nil })
	}
	rig.boundAndGiven(2)
	work, _, marked := strings.Cut(task, "\n\nTask report identity: ")
	if !marked {
		t.Fatalf("the task's brief names no report identity: %q", task)
	}
	var given []string
	for _, sent := range conn.Prompts() {
		if strings.Contains(sent.Message, work) {
			given = append(given, sent.DeliveryID)
		}
	}
	if !slices.Equal(given, []string{second.BindingID}) {
		t.Fatalf("the new process was sent the task under %v, want it once, under binding %s: %+v", given, second.BindingID, conn.Prompts())
	}

	sent := len(conn.Prompts())
	rig.reconcile("leave the given task alone")
	rig.drain()
	rig.settle(worker)
	if now := conn.Prompts(); len(now) != sent {
		t.Fatalf("the new process was sent more after another reconcile and outbox pass: %+v", now)
	}
}

func TestAnUpdateAnswerRemainsUnfinishedAfterTheRoundEnds(t *testing.T) {
	t.Parallel()
	rig, _ := aWorkerWithItsPhasesTask(t)
	worker := claim.RoleImplementer
	token := rig.tokens[worker]
	delivery := rig.claimOf(worker).Pending.ID
	rig.handle(worker, supervise.StreamTurnStart{Claim: token})
	rig.drifts(podUpdateDrift)
	rig.tick()
	rig.awaitRound(worker, podUpdateRound)
	rig.signal(worker, "a1b2c3d")
	stored, found, err := rig.st.ReadClaim(rig.ctx, token)
	if err != nil || !found || stored.Pending == nil || stored.Pending.PhaseAssignmentRevision == stored.WorkRevision {
		t.Fatalf("after the answer the stored claim is %+v, found %v, error %v; want the assignment at an earlier work revision", stored, found, err)
	}
	rig.handle(worker, supervise.StreamTurnEnd{Claim: token})
	rig.handle(worker, supervise.PodUpdateEnded{Claim: token, Round: podUpdateRound})
	rig.handle(worker, supervise.StreamPromptResult{Claim: token, DeliveryID: delivery, AgentInvoked: true, Status: "completed"})
	rig.awaitClaim(worker, "the answered assignment to retire", func(c supervise.Claim) bool { return c.Pending == nil })
	if completed := rig.claimOf(worker).CompletedPhase; completed.Session != "" {
		t.Fatalf("the stopped task recorded a completion after the round ended: %+v", completed)
	}
	rig.displacedInto(worker, podUpdateReplacementPod)
	rig.readyGivenNoStart()
}

func TestAnUpdateAnswerBeforeTheTurnFrameKeepsTheTaskOwed(t *testing.T) {
	t.Parallel()
	rig, _ := aWorkerWithItsPhasesTask(t)
	worker := claim.RoleImplementer
	token := rig.tokens[worker]
	pending := rig.claimOf(worker).Pending
	if pending == nil || !pending.Prompted || !pending.ConfirmedAt.IsZero() || !pending.PhaseAssignment {
		t.Fatalf("the initial task is %+v, want a prompted and unconfirmed phase assignment", pending)
	}
	delivery := pending.ID
	rig.drifts(podUpdateDrift)
	rig.tick()
	rig.awaitRound(worker, podUpdateRound)
	rig.signal(worker, "a1b2c3d")
	stored, found, err := rig.st.ReadClaim(rig.ctx, token)
	if err != nil || !found || stored.Pending == nil || stored.Pending.PhaseAssignmentRevision == stored.WorkRevision {
		t.Fatalf("the answer before the turn frame left %+v, found %v, error %v; want the assignment at an earlier work revision", stored, found, err)
	}
	rig.handle(worker, supervise.StreamTurnStart{Claim: token})
	rig.handle(worker, supervise.StreamTurnEnd{Claim: token})
	rig.handle(worker, supervise.PodUpdateEnded{Claim: token, Round: podUpdateRound})
	rig.handle(worker, supervise.StreamPromptResult{Claim: token, DeliveryID: delivery, AgentInvoked: true, Status: "completed"})
	rig.awaitClaim(worker, "the answered assignment to retire", func(c supervise.Claim) bool { return c.Pending == nil })
	if completed := rig.claimOf(worker).CompletedPhase; completed.Session != "" {
		t.Fatalf("the interrupted task recorded a completion: %+v", completed)
	}
	rig.displacedInto(worker, podUpdateReplacementPod)
	rig.readyGivenNoStart()
	t.Run("an answer after the assignment retired preserves its completion", func(t *testing.T) {
		rig, _ := aWorkerWithItsPhasesTask(t)
		worker := claim.RoleImplementer
		token := rig.tokens[worker]
		run := roleEntryRun(t, rig.pool, podUpdateIssue, worker)
		delivery := rig.claimOf(worker).Pending.ID
		rig.handle(worker, supervise.StreamTurnStart{Claim: token})
		rig.handle(worker, supervise.StreamTurnEnd{Claim: token})
		rig.handle(worker, supervise.StreamPromptResult{Claim: token, DeliveryID: delivery, AgentInvoked: true, Status: "completed"})
		rig.awaitClaim(worker, "the completed assignment to retire", func(c supervise.Claim) bool { return c.Pending == nil })
		before, found, err := rig.st.ReadClaim(rig.ctx, token)
		if err != nil || !found || !before.CompletedPhase.Matches(before.Session, 1, phase.Implementing, run.Ref.Task().String(), silenceEntry, before.WorkRevision) {
			t.Fatalf("before the answer, stored claim = %+v, found %v, error %v; want the current completion", before, found, err)
		}
		rig.drifts(podUpdateDrift)
		rig.tick()
		rig.awaitRound(worker, podUpdateRound)
		rig.signal(worker, "a1b2c3d")
		after, found, err := rig.st.ReadClaim(rig.ctx, token)
		if err != nil || !found || after.Pending != nil || after.WorkRevision != before.WorkRevision ||
			after.CompletedPhase != before.CompletedPhase ||
			!after.CompletedPhase.Matches(after.Session, 1, phase.Implementing, run.Ref.Task().String(), silenceEntry, after.WorkRevision) {
			t.Fatalf("after the answer, stored claim = %+v, found %v, error %v; want the unchanged current completion %+v",
				after, found, err, before.CompletedPhase)
		}
	})
}

func TestAReplacedPhaseWorkerWhosePhaseIsOverIsSentNothing(t *testing.T) {
	t.Parallel()
	rig, _ := aWorkerWithItsPhasesTask(t)
	worker := claim.RoleImplementer
	rig.answersInsideItsTask(worker, func() { rig.drifts(podUpdateDrift) })
	rig.movesTo(phase.Testing)
	rig.replacedAndBack(worker)
	conn := rig.workers[worker]

	rig.drain()
	rig.settle(worker)
	if got := rig.starts(); len(got) != 0 {
		t.Fatalf("the supervise rows of %s = %+v, want none: the implementer's phase is over", podUpdateIssue, got)
	}
	if sent := conn.Prompts(); len(sent) != 0 {
		t.Fatalf("the new process was sent %+v, want nothing: its phase is over", sent)
	}
}

func (r *podUpdateRig) drain() *outboxPublisher {
	r.t.Helper()
	publisher := &outboxPublisher{}
	runner := &outbox{pool: r.pool, records: r.records, project: podUpdateProject, dispatchProject: "LEGION",
		supervisor: r.sup, trees: r.st, notices: publisher, log: quietLogger(), now: r.clock.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: r.clock.Now}
	for range 6 {
		if err := runner.RunOnce(r.ctx); err != nil {
			r.t.Fatalf("run the outbox: %v", err)
		}
	}
	return publisher
}

func (r *podUpdateRig) issue() record.Issue {
	r.t.Helper()
	var issue *record.Issue
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		issue, err = r.records.Issue(r.ctx, tx, podUpdateIssue)
		return err
	}); err != nil || issue == nil {
		r.t.Fatalf("read the record of %s: %+v, %v", podUpdateIssue, issue, err)
	}
	return *issue
}

func (r *podUpdateRig) movesTo(to phase.Phase) {
	r.t.Helper()
	issue := r.issue()
	if to == phase.Held {
		issue.Hold = &record.Hold{From: issue.Phase}
	}
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := seedIssueAt(ctx, tx, r.records, issue, to)
		return err
	}); err != nil {
		r.t.Fatalf("move %s to %s: %v", podUpdateIssue, to, err)
	}
}
