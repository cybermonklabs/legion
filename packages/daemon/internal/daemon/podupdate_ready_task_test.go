package daemon

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func (r *podUpdateRig) readiesAsTheBootBinds() {
	r.sup.OnDurableState(podUpdateWorkflow(r.pool, r.records, r.clock, r.log).claimDurableState)
}

func aWorkerWithItsPhasesTask(t *testing.T) (*podUpdateRig, string) {
	t.Helper()
	return givePodWorkerItsPhaseTask(t, aSilentPhaseWorker(t))
}

func givePodWorkerItsPhaseTask(t *testing.T, rig *podUpdateRig) (*podUpdateRig, string) {
	t.Helper()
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

func TestAReplacedPhaseWorkerGetsItsUnfinishedTaskOnceWhenItsNewProcessIsReady(t *testing.T) {
	t.Parallel()
	rig, task := aWorkerWithItsPhasesTask(t)
	worker := claim.RoleImplementer
	rig.answersInsideItsTask(worker, func() { rig.drifts(podUpdateDrift) })
	rig.replacedAndBack(worker)
	conn := rig.workers[worker]

	testwait.Eventually(t, "the ready to queue the worker's task", func() bool { return len(rig.starts()) > 0 })
	rig.drain()
	testwait.Eventually(t, "the worker's task to reach its new process", func() bool { return len(conn.Prompts()) > 0 })
	want := task + stepGuidanceAfterMarker(t, claim.RoleImplementer, phase.Implementing, 6)
	if sent := conn.Prompts(); len(sent) != 1 || sent[0].Message != want {
		t.Fatalf("the new process was sent %+v, want the one prompt of the task the worker held, %q", sent, want)
	}

	rig.drain()
	rig.settle(worker)
	if sent := conn.Prompts(); len(sent) != 1 {
		t.Fatalf("the new process was sent %d prompts after another outbox pass, want the one task: %+v", len(sent), sent)
	}
}

func TestAReplacedCodexWorkerGetsItsRestoredAssignmentWithoutASecondCopy(t *testing.T) {
	t.Parallel()
	worker := claim.RoleImplementer
	rig := newPodUpdateRigWith(t, podUpdateRigOptions{backend: runtime.BackendCodex}, silentWorker(worker))
	rig.assigns(worker, silenceEntry)
	givePodWorkerItsPhaseTask(t, rig)
	c := rig.claimOf(worker)
	m, ok := rig.sup.Machine(c.Token)
	if !ok || c.RecordedSessionBackend() != runtime.BackendCodex || c.Pending == nil || !c.Pending.PhaseAssignment {
		t.Fatalf("before the update the claim holds %+v; want a supervised Codex phase assignment", c)
	}
	id := c.Pending.ID
	if fired := rig.clock.fireKind(supervise.TimerTurn); fired != 1 {
		t.Fatalf("fired %d waits for the initial prompt's turn, want one", fired)
	}
	rig.settle(worker)
	asked, err := m.AskTask(rig.ctx, c, c.Pending.Generation, phase.Implementing, nil)
	if err != nil || asked.DeliveryID != id {
		t.Fatalf("AskTask = %+v, %v; want %s", asked, err, id)
	}
	rig.handle(worker, supervise.StreamTurnStart{Claim: c.Token})
	if err := m.AskCarried(rig.ctx, c, id); err != nil {
		t.Fatal(err)
	}
	rig.drifts(podUpdateDrift)
	rig.tick()
	rig.awaitRound(worker, podUpdateRound)
	rig.signal(worker, "a1b2c3d")
	rig.handle(worker, supervise.StreamTurnEnd{Claim: c.Token})
	rig.awaitClaim(worker, "retirement before the delayed outcome", func(c supervise.Claim) bool { return c.Pending == nil })

	refusal := supervise.RequestTurnOutcome{Claim: c.Token, Generation: c.Generation, Sequence: 1,
		Unprompted: true, Carried: id, Refused: true, HTTPStatus: 429}
	rig.handle(worker, refusal)
	rig.handle(worker, refusal)
	stored, found, err := rig.st.ReadClaim(rig.ctx, c.Token)
	if p := stored.Pending; err != nil || !found || p == nil || p.ID != id || p.ProviderErrorRetries != 1 {
		t.Fatalf("stored delivery after the repeated 429 = %+v, found %t, err %v; want one retry of %s", p, found, err, id)
	}
	if old := rig.workers[worker].Prompts(); len(old) != 1 {
		t.Fatalf("the held worker received %d prompts, want only the original", len(old))
	}

	rig.replacedAndBack(worker)
	ready := rig.claimOf(worker)
	if ready.Generation <= c.Generation || ready.Session != c.Session || ready.RecordedSessionBackend() != runtime.BackendCodex {
		t.Fatalf("new pod ready at generation %d with session %q and backend %q; want a new generation of the same Codex session",
			ready.Generation, ready.Session, ready.RecordedSessionBackend())
	}
	rig.awaitReadyTaskRefusal(ready.Generation, workflow.ReadyNoTaskHoldsWork)
	conn := rig.workers[worker]
	testwait.Eventually(t, "the replacement worker to receive the retry", func() bool { return len(conn.Prompts()) > 0 })
	rig.settle(worker)
	rig.drain()
	rig.settle(worker)
	got := conn.Prompts()
	if len(got) != 1 || got[0].DeliveryID != id || got[0].SendID == "" {
		t.Fatalf("the replacement worker got %+v, want only the restored delivery %s", got, id)
	}
	rig.handle(worker, supervise.StreamTurnStart{Claim: c.Token, DeliveryID: id})
	rig.handle(worker, supervise.StreamTurnEnd{Claim: c.Token})
	rig.handle(worker, supervise.StreamPromptResult{Claim: c.Token, Generation: ready.Generation,
		DeliveryID: id, SendID: got[0].SendID, TurnSequence: 1, AgentInvoked: true, Status: "completed"})
	rig.awaitClaim(worker, "the retried task to record its completion", func(c supervise.Claim) bool {
		return c.Pending == nil && c.CompletedPhase.Matches(c.Session, stored.Pending.Generation, phase.Implementing,
			stored.Pending.PlanTask, silenceEntry, c.WorkRevision)
	})
	rig.reportsNothingRunning(worker)
	rig.displacedInto(worker, podUpdatePreviousPod)
	nextReady := rig.claimOf(worker)
	if nextReady.Generation <= ready.Generation || nextReady.Session != c.Session {
		t.Fatalf("second replacement ready at generation %d with session %q; want a later generation of %s",
			nextReady.Generation, nextReady.Session, c.Session)
	}
	rig.awaitReadyTaskRefusal(nextReady.Generation, workflow.ReadyNoTaskCompleted)
	rig.drain()
	rig.settle(worker)
	if got := rig.workers[worker].Prompts(); len(got) != 0 {
		t.Fatalf("the completed task was delivered after the next ready: %+v", got)
	}
}

func (r *podUpdateRig) awaitReadyTaskRefusal(launch uint64, reason string) {
	r.t.Helper()
	testwait.Eventually(r.t, "the replacement ready to give no new task: "+reason, func() bool {
		for _, line := range linesOf(r.t, r.logs, workflow.ReadyNoTaskLine) {
			if line["reason"] == reason && line["launch"] == float64(launch) {
				return true
			}
		}
		return false
	})
}

func TestAnUpdateAnswerRemainsUnfinishedAfterTheRoundEnds(t *testing.T) {
	t.Parallel()
	rig, task := aWorkerWithItsPhasesTask(t)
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
	testwait.Eventually(t, "the replacement's ready to queue the unfinished task", func() bool { return len(rig.starts()) > 0 })
	rig.drain()
	if held := rig.claimOf(worker).Pending; held == nil || held.Task != task {
		t.Fatalf("the replacement holds %+v, want the unfinished phase task %q", held, task)
	}
	conn := rig.workers[worker]
	testwait.Eventually(t, "the recomposed task to reach the replacement's process", func() bool { return len(conn.Prompts()) > 0 })
	rig.settle(worker)
	sent := conn.Prompts()
	again := sent[len(sent)-1]
	ready := rig.claimOf(worker)
	rig.handle(worker, supervise.StreamTurnStart{Claim: token, DeliveryID: again.DeliveryID})
	rig.handle(worker, supervise.StreamTurnEnd{Claim: token})
	rig.handle(worker, supervise.StreamPromptResult{Claim: token, Generation: ready.Generation, DeliveryID: again.DeliveryID,
		SendID: again.SendID, TurnSequence: 2, AgentInvoked: true, Status: "completed"})
	rig.awaitClaim(worker, "the recomposed task to record its completion", func(c supervise.Claim) bool {
		return c.Pending == nil && c.CompletedPhase.Matches(c.Session, stored.Pending.Generation, phase.Implementing,
			stored.Pending.PlanTask, silenceEntry, c.WorkRevision)
	})
	rig.reportsNothingRunning(worker)
	rig.displacedInto(worker, podUpdatePreviousPod)
	next := rig.claimOf(worker)
	rig.awaitReadyTaskRefusal(next.Generation, workflow.ReadyNoTaskCompleted)
	rig.drain()
	rig.settle(worker)
	if got := rig.workers[worker].Prompts(); len(got) != 0 {
		t.Fatalf("the completed phase work was sent again after the next ready: %+v", got)
	}
}

func TestAnUpdateAnswerBeforeTheTurnFrameKeepsTheTaskOwed(t *testing.T) {
	t.Parallel()
	rig, task := aWorkerWithItsPhasesTask(t)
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
