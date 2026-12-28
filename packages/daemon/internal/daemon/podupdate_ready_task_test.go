package daemon

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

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
	rig.awaitClaim(worker, "the task to be acknowledged", func(c supervise.Claim) bool {
		return c.Pending != nil && !c.Pending.DeliveredAt.IsZero()
	})
	return rig, task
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
	r.awaitReplacement(1, "once the worker had answered")
	r.awaitSwept(role, "its round to end with the pod", func(c supervise.Claim) bool { return c.UpdateRound == "" })
	r.reportsNothingRunning(role)
	r.displacedInto(role, podUpdateReplacementPod)
}

// TestAReplacedPhaseWorkerGetsItsUnfinishedTaskOnceWhenItsNewProcessIsReady: a worker that answers
// its pod's update round inside the turn of its task launch's task, with no report to Dispatch, gets
// that task again when the pod replacement's process is ready, in one prompt, and another task
// reconcile pass sends it no second copy.
func TestAReplacedPhaseWorkerGetsItsUnfinishedTaskOnceWhenItsNewProcessIsReady(t *testing.T) {
	t.Parallel()
	f := newTaskReadyRig(t)
	first := f.latest()
	delivery := f.m.Claim().Pending.ID
	f.handle(supervise.StreamTurnStart{Claim: f.worker, DeliveryID: delivery})
	f.answersPodUpdateRound()
	f.holdsTaskOf("the answer inside the task's turn", delivery, first, true)
	f.handle(supervise.StreamTurnEnd{Claim: f.worker})
	f.handle(supervise.StreamPromptResult{Claim: f.worker, DeliveryID: delivery, AgentInvoked: true, Status: "completed"})
	f.holdsTaskOf("the answered turn's completed result", delivery, first, true)
	f.handle(supervise.PodUpdateEnded{Claim: f.worker, Round: podUpdateRound})
	f.die(true)
	f.comeBack(readyTaskSession)
	held := f.owedTask(readyTaskText)
	if held.TaskLaunch.Attempt != first.Attempt || held.TaskLaunch.Launch != first.Launch+1 {
		t.Fatalf("the new process holds %+v, want the unfinished task of attempt %s on launch %d", held, first.Attempt, first.Launch+1)
	}
	if sent := f.sendsOf(held.ID); sent != 1 {
		t.Fatalf("the new process was sent the task %s in %d prompts, want one", held.ID, sent)
	}
	starts := f.starts()
	f.pass("reconcile the replacement's task again")
	if again := f.launchTask("after another pass", readyTaskText); again.ID != held.ID {
		t.Fatalf("after another pass the new process holds %+v, want the one task %s", again, held.ID)
	}
	if sent := f.sendsOf(held.ID); sent != 1 || f.starts() != starts {
		t.Fatalf("after another pass the task %s went out in %d prompts after %d new starts, want one prompt and no start", held.ID, sent, f.starts()-starts)
	}
}

// TestAnUpdateAnswerRemainsUnfinishedAfterTheRoundEnds: a worker that answers its pod's update round
// inside the turn of its task launch's task still owes the task when the round ends before the
// turn's completed result: with no report to Dispatch the claim keeps the launch's delivery, and
// after the pod replacement the come-back's launch delivers the task again.
func TestAnUpdateAnswerRemainsUnfinishedAfterTheRoundEnds(t *testing.T) {
	t.Parallel()
	f := newTaskReadyRig(t)
	first := f.latest()
	delivery := f.m.Claim().Pending.ID
	f.handle(supervise.StreamTurnStart{Claim: f.worker, DeliveryID: delivery})
	f.answersPodUpdateRound()
	f.holdsTaskOf("the answer inside the task's turn", delivery, first, true)
	f.handle(supervise.StreamTurnEnd{Claim: f.worker})
	f.handle(supervise.PodUpdateEnded{Claim: f.worker, Round: podUpdateRound})
	f.handle(supervise.StreamPromptResult{Claim: f.worker, DeliveryID: delivery, AgentInvoked: true, Status: "completed"})
	f.holdsTaskOf("the completed result after the round ended", delivery, first, true)
	f.pass("reconcile the unreported task after the round ended")
	f.holdsTaskOf("the live pass after the round ended", delivery, first, true)
	f.die(true)
	f.comeBack(readyTaskSession)
	if held := f.owedTask(readyTaskText); held.TaskLaunch.Attempt != first.Attempt || held.TaskLaunch.Launch != first.Launch+1 {
		t.Fatalf("the replacement holds %+v, want the unfinished task of attempt %s on launch %d", held, first.Attempt, first.Launch+1)
	}
}

// TestAnUpdateAnswerBeforeTheTurnFrameKeepsTheTaskOwed: a worker that answers its pod's update
// round (ready_for_update) after its task launch's task reached it, but before the turn frame that
// takes the task, still owes the task. Only a report Dispatch accepted ends a task launch's task, so
// the answered turn's result leaves the launch's delivery on the worker's claim, the task reconcile
// keeps it, and after the pod replacement the come-back's launch delivers the task again.
func TestAnUpdateAnswerBeforeTheTurnFrameKeepsTheTaskOwed(t *testing.T) {
	t.Parallel()
	f := newTaskReadyRig(t)
	first := f.latest()
	pending := f.m.Claim().Pending
	if pending == nil || pending.TaskLaunch == nil || *pending.TaskLaunch != first.TaskLaunch || !pending.Prompted || !pending.ConfirmedAt.IsZero() {
		t.Fatalf("the initial task is %+v, want the prompted and unconfirmed task of launch %+v", pending, first.TaskLaunch)
	}
	delivery := pending.ID
	f.answersPodUpdateRound()
	f.holdsTaskOf("the answer before the turn frame", delivery, first, false)
	f.handle(supervise.StreamTurnStart{Claim: f.worker, DeliveryID: delivery})
	f.handle(supervise.StreamTurnEnd{Claim: f.worker})
	f.handle(supervise.PodUpdateEnded{Claim: f.worker, Round: podUpdateRound})
	f.handle(supervise.StreamPromptResult{Claim: f.worker, DeliveryID: delivery, AgentInvoked: true, Status: "completed"})
	f.holdsTaskOf("the answered turn's completed result", delivery, first, true)
	f.pass("reconcile the answered task while its session is live")
	f.holdsTaskOf("the live pass over the unreported task", delivery, first, true)
	before := f.prompts()
	f.die(true)
	f.comeBack(readyTaskSession)
	if held := f.owedTask(readyTaskText); held.TaskLaunch.Attempt != first.Attempt || held.TaskLaunch.Launch != first.Launch+1 {
		t.Fatalf("the replacement holds %+v, want the unfinished task of attempt %s on launch %d", held, first.Attempt, first.Launch+1)
	}
	if got := f.prompts(); got != before+2 {
		t.Fatalf("the replacement received %d prompts before and %d after, want its recovery notice and its task", before, got)
	}
	t.Run("an answer after the assignment retired preserves its completion", func(t *testing.T) {
		f := newTaskReadyRig(t)
		f.work("completed")
		f.report()
		f.pass("settle the reported task")
		done, prompts, starts := f.latest(), f.prompts(), f.starts()
		f.noRepeat("before the answer", done, prompts, starts)
		f.answersPodUpdateRound()
		if after := f.persisted(); after.Pending != nil {
			t.Fatalf("after the answer the stored claim holds %+v, want no task: the reported task stays done", after.Pending)
		}
		f.handle(supervise.PodUpdateEnded{Claim: f.worker, Round: podUpdateRound})
		f.die(true)
		f.pass("reconcile the reported task after the pod replacement")
		f.noRepeat("after the answer and the pod replacement", done, prompts, starts)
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

func TestAnUpdateThatKeepsItsPodSendsItsWorkerNothing(t *testing.T) {
	t.Parallel()
	rig, _ := aWorkerWithItsPhasesTask(t)
	worker := claim.RoleImplementer
	conn := rig.workers[worker]
	rig.rt.ScriptWorkspaceWork(podUpdateIssue, roundUnpushed)
	rig.answersInsideItsTask(worker, func() {
		newPodUpdateRoute(t, rig.s, rig.sup, quietLogger()).answered(podUpdateIssue, requestedRound)
	})
	rig.roundEndsKept("over the unpushed commit", worker)

	rig.drain()
	rig.settle(worker)
	if got := rig.starts(); len(got) != 0 {
		t.Fatalf("the supervise rows of %s = %+v, want none: the pod and its worker's process are kept", podUpdateIssue, got)
	}
	if sent := conn.Prompts(); len(sent) != 1 {
		t.Fatalf("the worker was sent %d prompts, want only the task it took before the round: %+v", len(sent), sent)
	}
}

// answersPodUpdateRound opens a pod update round on the task worker's claim, as the sweep does over
// drift that breaks the worker's pod, and has the worker answer it (ready_for_update).
func (f *taskReadyRig) answersPodUpdateRound() {
	f.t.Helper()
	f.handle(supervise.PodUpdateOpen{Claim: f.worker, Round: podUpdateRound, Reasons: recordedReasons(podUpdateDrift)})
	c := f.m.Claim()
	if c.UpdateRound != podUpdateRound {
		f.t.Fatalf("the worker's claim is in update round %q, want %q", c.UpdateRound, podUpdateRound)
	}
	f.handle(supervise.PodUpdateSignalled{Claim: f.worker, Generation: c.Generation, Session: c.Session, Round: podUpdateRound, Head: "a1b2c3d"})
	if stored := f.persisted(); stored.UpdateRound != podUpdateRound || stored.UpdateSignalledAt == nil {
		f.t.Fatalf("after the answer the stored claim is in round %q, answered at %v; want round %q answered", stored.UpdateRound, stored.UpdateSignalledAt, podUpdateRound)
	}
}

// holdsTaskOf fails unless the worker's stored claim still holds the given delivery of the task
// launch, taken by a turn when taken says so, and the launch is still the task's open launch.
func (f *taskReadyRig) holdsTaskOf(stage, delivery string, launch store.SavedTaskLaunch, taken bool) {
	f.t.Helper()
	p := f.persisted().Pending
	if p == nil || p.ID != delivery || p.TaskLaunch == nil || *p.TaskLaunch != launch.TaskLaunch || p.ConfirmedAt.IsZero() == taken {
		f.t.Fatalf("after %s the stored claim holds %+v, want the owed task %s of launch %+v (taken by a turn: %t)", stage, p, delivery, launch.TaskLaunch, taken)
	}
	if l := f.latest(); l.TaskLaunch != launch.TaskLaunch || l.EndedAt != nil {
		f.t.Fatalf("after %s the task's latest launch is %+v, want launch %+v still open", stage, l, launch.TaskLaunch)
	}
}

// sendsOf counts the prompts the worker's connection received for the delivery.
func (f *taskReadyRig) sendsOf(id string) int {
	n := 0
	for _, prompt := range f.conn.Prompts() {
		if prompt.DeliveryID == id {
			n++
		}
	}
	return n
}
