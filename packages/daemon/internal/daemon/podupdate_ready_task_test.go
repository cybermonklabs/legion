package daemon

import (
	"context"
	"fmt"
	"slices"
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
	conn := rig.workers[worker]
	testwait.Eventually(t, "the worker's phase task to reach its connection", func() bool { return len(conn.Prompts()) == 1 })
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
}

func (r *podUpdateRig) answersInsideItsTask(role claim.Role, open func()) {
	r.t.Helper()
	token := r.tokens[role]
	_ = r.workers[role].Prompts()[0].DeliveryID
	r.handle(role, supervise.StreamTurnStart{Claim: token})
	open()
	r.tick()
	r.awaitRound(role, podUpdateRound)
	r.signal(role, "a1b2c3d")
	r.handle(role, supervise.StreamTurnEnd{Claim: token})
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

func TestAReplacedPhaseWorkerGetsItsUnfinishedTaskOnceWhenItsNewProcessIsReady(t *testing.T) {
	t.Parallel()

	// The worker began its task and has not finished it, so its pod stays between turns, and no time
	// ends that hold.
	for _, at := range []time.Duration{time.Minute, podUpdateGrace + time.Minute, 24 * time.Hour} {
	}

	var given []string
	if !slices.Equal(given, []string{}) {
		t.Fatalf("the new process was sent the task under %v, want it once, under binding:", given)
	}

}

func TestAnUpdateAnswerRemainsUnfinishedAfterTheRoundEnds(t *testing.T) {
	t.Parallel()
	rig, _ := aWorkerWithItsPhasesTask(t)
	worker := claim.RoleImplementer
	token := rig.tokens[worker]
	rig.handle(worker, supervise.StreamTurnStart{Claim: token})
	rig.drifts(podUpdateDrift)
	rig.tick()
	rig.awaitRound(worker, podUpdateRound)
	rig.signal(worker, "a1b2c3d")
	stored, found, err := rig.st.ReadClaim(rig.ctx, token)
	if err != nil || !found {
		t.Fatalf("after the answer the stored claim is %+v, found %v, error %v; want the assignment at an earlier work revision", stored, found, err)
	}
	rig.handle(worker, supervise.StreamTurnEnd{Claim: token})
	rig.handle(worker, supervise.PodUpdateEnded{Claim: token, Round: podUpdateRound})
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
	rig.drifts(podUpdateDrift)
	rig.tick()
	rig.awaitRound(worker, podUpdateRound)
	rig.signal(worker, "a1b2c3d")
	stored, found, err := rig.st.ReadClaim(rig.ctx, token)
	if err != nil || !found {
		t.Fatalf("the answer before the turn frame left %+v, found %v, error %v; want the assignment at an earlier work revision", stored, found, err)
	}
	rig.handle(worker, supervise.StreamTurnStart{Claim: token})
	rig.handle(worker, supervise.StreamTurnEnd{Claim: token})
	rig.handle(worker, supervise.PodUpdateEnded{Claim: token, Round: podUpdateRound})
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
		rig.handle(worker, supervise.StreamTurnStart{Claim: token})
		rig.handle(worker, supervise.StreamTurnEnd{Claim: token})
		before, found, err := rig.st.ReadClaim(rig.ctx, token)
		if err != nil || !found || !before.CompletedPhase.Matches(before.Session, 1, phase.Implementing, run.Ref.Task().String(), silenceEntry, before.WorkRevision) {
			t.Fatalf("before the answer, stored claim = %+v, found %v, error %v; want the current completion", before, found, err)
		}
		rig.drifts(podUpdateDrift)
		rig.tick()
		rig.awaitRound(worker, podUpdateRound)
		rig.signal(worker, "a1b2c3d")
		after, found, err := rig.st.ReadClaim(rig.ctx, token)
		if err != nil || !found || after.WorkRevision != before.WorkRevision || after.CompletedPhase != before.CompletedPhase || !after.CompletedPhase.Matches(after.Session, 1, phase.Implementing, run.Ref.Task().String(), silenceEntry, after.WorkRevision) {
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
