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
	testwait.Eventually(t, "the worker's phase task to be stored by Envoy", func() bool {
		sent := rig.published(worker)
		return len(sent) == 1 && sent[0].EventID != ""
	})
	rig.awaitClaim(worker, "the task's publication to be recorded", func(c supervise.Claim) bool {
		return c.Pending != nil && c.Pending.EventID == rig.published(worker)[0].EventID
	})
	return rig, task
}

func (r *podUpdateRig) answersInsideItsTask(role claim.Role, open func()) {
	r.t.Helper()
	delivery := r.claimOf(role).Pending.ID
	r.takesTask(role)
	r.awaitClaim(role, "the turn to take the task", func(c supervise.Claim) bool {
		return c.Pending != nil && !c.Pending.ConfirmedAt.IsZero()
	})
	open()
	r.tick()
	r.awaitRound(role, podUpdateRound)
	r.signal(role, "a1b2c3d")
	r.endTurn(role, delivery)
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

func TestAReplacedPhaseWorkerGetsItsUnfinishedTaskOnceWhenItsNewProcessIsReady(t *testing.T) {
	t.Parallel()
	rig, task := aWorkerWithItsPhasesTask(t)
	worker := claim.RoleImplementer
	rig.answersInsideItsTask(worker, func() { rig.drifts(podUpdateDrift) })
	before := len(rig.published(worker))
	rig.replacedAndBack(worker)

	testwait.Eventually(t, "the ready to queue the worker's task", func() bool { return len(rig.starts()) > 0 })
	rig.drain()
	testwait.Eventually(t, "the worker's task to be published to its new process", func() bool { return len(rig.published(worker)) > before })
	sent := rig.published(worker)[before:]
	if len(sent) != 1 || sent[0].Message != task || sent[0].EventID == "" {
		t.Fatalf("Envoy published %+v to the replacement, want one stored card for the task %q", sent, task)
	}
	card := sent[0]
	c := rig.awaitClaim(worker, "the replacement's task publication to be recorded", func(c supervise.Claim) bool {
		return c.Pending != nil && c.Pending.ID == card.DeliveryID && c.Pending.EventID == card.EventID &&
			c.Pending.PublishedGeneration == c.Generation
	})
	if card.Holder != c.Session || !c.Pending.ConfirmedAt.IsZero() {
		t.Fatalf("Envoy stored %+v for the claim holding %+v, want an unconfirmed task for the replacement's session %q", card, c.Pending, c.Session)
	}

	rig.drain()
	rig.settle(worker)
	if sent := rig.published(worker)[before:]; len(sent) != 1 {
		t.Fatalf("Envoy published %d tasks to the replacement after another outbox pass, want one: %+v", len(sent), sent)
	}
	rig.takesTask(worker)
	rig.awaitClaim(worker, "the replacement to take the card", func(c supervise.Claim) bool {
		return c.Pending != nil && c.Pending.ID == card.DeliveryID && !c.Pending.ConfirmedAt.IsZero()
	})
}

// A round can end right after the turn of the task the worker stopped to answer it. That turn's
// end must not certify the task, and the round's end after it changes nothing of that: the
// replacement's ready gives the task back.
func TestAnUpdateAnswerRemainsUnfinishedAfterTheRoundEnds(t *testing.T) {
	t.Parallel()
	rig, task := aWorkerWithItsPhasesTask(t)
	worker := claim.RoleImplementer
	token := rig.tokens[worker]
	delivery := rig.claimOf(worker).Pending.ID
	rig.takesTask(worker)
	rig.drifts(podUpdateDrift)
	rig.tick()
	rig.awaitRound(worker, podUpdateRound)
	rig.signal(worker, "a1b2c3d")
	stored, found, err := rig.st.ReadClaim(rig.ctx, token)
	if err != nil || !found || stored.Pending == nil || stored.Pending.PhaseAssignmentRevision == stored.WorkRevision {
		t.Fatalf("after the answer the stored claim is %+v, found %v, error %v; want the assignment at an earlier work revision", stored, found, err)
	}
	rig.endTurn(worker, delivery)
	rig.handle(worker, supervise.PodUpdateEnded{Claim: token, Round: podUpdateRound})
	rig.awaitClaim(worker, "the answered assignment to retire", func(c supervise.Claim) bool { return c.Pending == nil })
	if completed := rig.claimOf(worker).CompletedPhase; completed.Session != "" {
		t.Fatalf("the stopped task recorded a completion after the round ended: %+v", completed)
	}
	rig.displacedInto(worker, podUpdateReplacementPod)
	testwait.Eventually(t, "the replacement's ready to queue the unfinished task", func() bool { return len(rig.starts()) > 0 })
	rig.drain()
	if held := rig.claimOf(worker).Pending; held == nil || held.Task != task {
		t.Fatalf("the replacement holds %+v, want the unfinished phase task %q", held, task)
	}
}

// The worker's answer can reach the daemon before the card of the task it holds. The task was
// already published, so the turn that takes it later cannot certify that it completed
// uninterrupted.
func TestAnUpdateAnswerBeforeTheTurnFrameKeepsTheTaskOwed(t *testing.T) {
	t.Parallel()
	rig, task := aWorkerWithItsPhasesTask(t)
	worker := claim.RoleImplementer
	token := rig.tokens[worker]
	pending := rig.claimOf(worker).Pending
	if pending == nil || !pending.Prompted || !pending.ConfirmedAt.IsZero() || !pending.PhaseAssignment {
		t.Fatalf("the initial task is %+v, want a published and unconfirmed phase assignment", pending)
	}
	delivery := pending.ID
	rig.drifts(podUpdateDrift)
	rig.tick()
	rig.awaitRound(worker, podUpdateRound)
	rig.signal(worker, "a1b2c3d")
	stored, found, err := rig.st.ReadClaim(rig.ctx, token)
	if err != nil || !found || stored.Pending == nil || stored.Pending.PhaseAssignmentRevision == stored.WorkRevision {
		t.Fatalf("the answer before the card left %+v, found %v, error %v; want the assignment at an earlier work revision", stored, found, err)
	}
	rig.takesTask(worker)
	rig.endTurn(worker, delivery)
	rig.handle(worker, supervise.PodUpdateEnded{Claim: token, Round: podUpdateRound})
	rig.awaitClaim(worker, "the answered assignment to retire", func(c supervise.Claim) bool { return c.Pending == nil })
	if completed := rig.claimOf(worker).CompletedPhase; completed.Session != "" {
		t.Fatalf("the interrupted task recorded a completion: %+v", completed)
	}
	rig.displacedInto(worker, podUpdateReplacementPod)
	testwait.Eventually(t, "the replacement's ready to queue the unfinished task", func() bool { return len(rig.starts()) > 0 })
	rig.drain()
	if held := rig.claimOf(worker).Pending; held == nil || held.Task != task {
		t.Fatalf("the replacement holds %+v, want the unfinished phase task %q", held, task)
	}
	t.Run("an answer after the assignment retired preserves its completion", func(t *testing.T) {
		rig, _ := aWorkerWithItsPhasesTask(t)
		worker := claim.RoleImplementer
		token := rig.tokens[worker]
		run := roleEntryRun(t, rig.pool, podUpdateIssue, worker)
		delivery := rig.claimOf(worker).Pending.ID
		rig.takesTask(worker)
		rig.endTurn(worker, delivery)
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
	before := len(rig.published(worker))
	rig.replacedAndBack(worker)

	rig.drain()
	rig.settle(worker)
	if got := rig.starts(); len(got) != 0 {
		t.Fatalf("the supervise rows of %s = %+v, want none: the implementer's phase is over", podUpdateIssue, got)
	}
	if sent := rig.published(worker)[before:]; len(sent) != 0 {
		t.Fatalf("the new process was published %+v, want nothing: its phase is over", sent)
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
	if sent := rig.published(worker); len(sent) != 1 {
		t.Fatalf("the worker was published %d tasks, want only the task it took before the round: %+v", len(sent), sent)
	}
}
