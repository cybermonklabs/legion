package daemon

import (
	"context"
	"fmt"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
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
	rig := aSilentPhaseWorker(t)
	rig.readiesAsTheBootBinds()
	worker := claim.RoleImplementer
	task := resumeTaskOf(t, rig.pool, rig.engine, podUpdateIssue)
	run := roleEntryRun(t, rig.pool, podUpdateIssue, worker)
	start := record.SuperviseRequest{Op: "start", Tree: podUpdateIssue, Role: worker, Generation: 1,
		Claim: run.Claim, PlanTask: run.Ref.Task().String(),
		Phase: phase.Implementing, Task: task, Entry: silenceEntry, ResumeTask: true, ResendEntry: true}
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
	if len(rig.sent) != 1 || rig.sent[0].Target != rig.claimOf(worker).Session || !strings.Contains(rig.sent[0].Text, task) {
		t.Fatalf("the worker was sent %+v, want its phase task once: %q", rig.sent, task)
	}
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
	saved     map[uint64]*report.SavedTaskText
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
	if binding.TaskText != nil && d.saved[number] == nil {
		d.saved[number] = &report.SavedTaskText{Text: binding.TaskText.Text, BoundAt: new(time.Now())}
	}
	return report.Confirmation{Placement: &d.placement, TaskText: d.saved[number]}, nil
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

func (r *podUpdateTaskRig) boundAndGiven(number uint64) {
	r.t.Helper()
	r.snapshot.Attempts[0].Launches = append(r.snapshot.Attempts[0].Launches, dispatch.WorkflowLaunch{Number: number, Placement: &r.client.placement})
	r.reconcile(fmt.Sprintf("bind launch %d to its ready process", number))
	worker := r.claimOf(claim.RoleImplementer)
	if l := r.latest(); l.Launch != number || l.EndedAt != nil || l.ProcessGeneration != worker.Generation || l.Session != worker.Session {
		r.t.Fatalf("launch %d is %+v, want it bound to the worker's session %q at generation %d", number, l, worker.Session, worker.Generation)
	}
	if r.client.saved[number] == nil {
		r.t.Fatalf("Dispatch saved the task texts %v, want one for launch %d", r.client.saved, number)
	}
}

func aWorkerWithItsLaunchedTask(t *testing.T) *podUpdateTaskRig {
	t.Helper()
	rig := newPodUpdateRig(t)
	rig.readiesAsTheBootBinds()
	rig.sup.deps.TaskClaim, rig.sup.deps.TaskProcessHeld = rig.st.HasTaskClaim, rig.st.TaskProcessHeld
	worker := claim.RoleImplementer
	token := mustClaimToken(t, podUpdateIssue, worker)
	rig.tokens[worker], rig.workers[worker] = token, fake.NewConn()
	rig.conns.Register(token, rig.workers[worker])
	rig.rt.ScriptPodRepository(token, podUpdateRepo)
	rig.rt.ScriptSpawn(fake.SpawnResult{Locator: *podUpdateLocator(token, podUpdateIssue, podUpdatePod)})

	take, err := rig.st.ReserveTaskTake(rig.ctx, podUpdateIssue, podUpdateTask, 5)
	if err != nil {
		t.Fatalf("reserve the task: %v", err)
	}
	if err := rig.st.RecordTaskTake(rig.ctx, take, custodyTestAttempt); err != nil {
		t.Fatalf("record the taken task: %v", err)
	}
	client := &podUpdateTaskDispatch{store: rig.st, team: take.TeamRun, confirmed: map[uint64]report.Binding{}, saved: map[uint64]*report.SavedTaskText{},
		placement: report.Placement{Workspace: "issue", PlaceKey: podUpdateIssue, Repository: podUpdateRepo}}
	launched := &podUpdateTaskRig{podUpdateRig: rig, client: client,
		workflow: &workflowRuntime{pool: rig.pool, bootStore: rig.st, dispatch: client, dispatchProject: "LEGION", projectID: podUpdateProject,
			outbox: &outbox{supervisor: rig.sup}},
		snapshot: dispatch.WorkflowSnapshot{Issue: podUpdateIssue, Project: "LEGION", Open: true,
			Attempts: []dispatch.WorkflowAttempt{{ID: custodyTestAttempt, TaskKey: podUpdateTask, TeamRun: take.TeamRun, Current: true,
				Definition: dispatch.WorkflowTask{ID: podUpdateTask, Role: string(worker), Agent: string(worker), Repository: podUpdateRepo}}}},
		slot: dispatch.WorkflowTaskSlot{Key: podUpdateTask, TeamRun: take.TeamRun, Attempt: custodyTestAttempt, LaunchReady: true, ReadinessRevision: 6}}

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
	launched.boundAndGiven(1)
	return launched
}

func (r *podUpdateRig) roundOpensInsideItsTask(role claim.Role, open func()) {
	r.t.Helper()
	token := r.tokens[role]
	r.handle(role, supervise.StreamTurnStart{Claim: token})
	open()
	r.tick()
	r.awaitRound(role, podUpdateRound)
	r.handle(role, supervise.StreamTurnEnd{Claim: token})
}

func (r *podUpdateRig) replacedAndBack(role claim.Role) {
	r.t.Helper()
	r.roundEndsWithItsPod(role)
	r.displacedInto(role, podUpdateReplacementPod)
}

func (r *podUpdateRig) roundEndsWithItsPod(role claim.Role) {
	r.t.Helper()
	r.awaitReplacement(1, "once the worker's turn had ended")
	r.awaitSwept(role, "its round to end with the pod", func(c supervise.Claim) bool { return c.UpdateRound == "" })
	r.reportsNothingRunning(role)
}

func TestAReplacedPhaseWorkerGetsItsUnfinishedTaskOnceWhenItsNewProcessIsReady(t *testing.T) {
	t.Parallel()
	rig := aWorkerWithItsLaunchedTask(t)
	worker := claim.RoleImplementer
	token := rig.tokens[worker]
	first := rig.latest()
	rig.handle(worker, supervise.StreamTurnStart{Claim: token})
	rig.drifts(podUpdateDrift)
	rig.tick()
	rig.awaitRound(worker, podUpdateRound)
	rig.handle(worker, supervise.StreamTurnEnd{Claim: token})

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
	rig.displacedFor(worker, podUpdateReplacementPod)
	if l := rig.latest(); l.Launch != 1 || len(rig.rt.CallsOf("Resume")) != 0 {
		t.Fatalf("the displacement left launch %d and %d resumed processes, want both left to the task workflow", l.Launch, len(rig.rt.CallsOf("Resume")))
	}
	rig.reconcile("retire the replaced process's launch and start the next")
	second := rig.latest()
	if second.Launch != 2 || second.Claim != token || second.BindingID == first.BindingID || second.ProcessGeneration <= first.ProcessGeneration ||
		len(rig.rt.CallsOf("Resume")) != 1 || !slices.Equal(rig.client.retired, []uint64{1}) {
		t.Fatalf("after the replacement the launch is %+v, with %d resumed processes and the retired launches %v; want launch 2 with one new process and launch 1 retired",
			second, len(rig.rt.CallsOf("Resume")), rig.client.retired)
	}
	rig.registerInto(worker, podUpdateReplacementPod)
	rig.snapshot.Attempts[0].Launches[0].Retired = true
	rig.boundAndGiven(2)

	rig.reconcile("leave the given task alone")
	rig.drain()
	rig.settle(worker)
	if l := rig.latest(); l.Launch != 2 || l.BindingID != second.BindingID || len(rig.client.saved) != 2 || len(rig.rt.CallsOf("Resume")) != 1 || len(rig.sent) != 0 {
		t.Fatalf("after another reconcile and outbox pass the launch is %+v with %d resumed processes, the task texts %v and the messages %+v; want launch 2 alone, and no message",
			l, len(rig.rt.CallsOf("Resume")), rig.client.saved, rig.sent)
	}
}

func TestAReplacedPhaseWorkerWhosePhaseIsOverIsSentNothing(t *testing.T) {
	t.Parallel()
	rig, _ := aWorkerWithItsPhasesTask(t)
	worker := claim.RoleImplementer
	rig.roundOpensInsideItsTask(worker, func() { rig.drifts(podUpdateDrift) })
	rig.movesTo(phase.Testing)
	rig.sent = nil
	rig.replacedAndBack(worker)

	rig.drain()
	rig.settle(worker)
	if got := rig.starts(); len(got) != 0 {
		t.Fatalf("the supervise rows of %s = %+v, want none: the implementer's phase is over", podUpdateIssue, got)
	}
	if len(rig.sent) != 0 {
		t.Fatalf("the new process was sent %+v, want nothing: its phase is over", rig.sent)
	}
}

func (r *podUpdateRig) drain() *outboxPublisher {
	r.t.Helper()
	publisher := &outboxPublisher{}
	runner := &outbox{pool: r.pool, records: r.records, project: podUpdateProject, dispatchProject: "LEGION",
		supervisor: r.sup, trees: r.st, notices: publisher, log: quietLogger(), now: r.clock.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: r.clock.Now,
		reportSender: func(_ context.Context, msg notify.Message) error {
			r.sent = append(r.sent, msg)
			return nil
		}}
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
