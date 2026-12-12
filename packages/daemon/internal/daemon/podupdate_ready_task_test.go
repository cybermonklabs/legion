package daemon

// An update round's replacement carries a phase worker's unfinished assignment to the worker's new
// process. The worker holds its phase's task, answers the round from inside the turn that took it,
// and that turn's end retires the task, though the phase is not complete: a confirmed delivery lives
// as long as its turn (supervise's settle). The round's end sends only work still pending, so it
// sends nothing. What gives the worker its work back is its relaunch's ready, which is a workflow
// fact (claimDurableState, intake.ClaimReady): a phase worker that holds its phase and nothing
// pending is given its phase's task again when its new process is ready (workflow's
// readyWorkerTask), once, without waiting for the silence sweep, and the sweep then finds a worker
// that holds its task and sends nothing more. A worker whose phase is over, as where the issue has
// moved on to a phase its role does not work, is given nothing at that ready. An update that keeps
// its pod relaunches nothing, and so prompts nobody.
//
// The rig's ready is a workflow fact here as the boot makes it one (readiesAsTheBootBinds).

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// readiesAsTheBootBinds binds the daemon's one durable-state callback to every machine of the rig,
// as the boot binds it (workflowRuntime.attach): a claim's ready and its failure are workflow
// facts, applied by the rig's engine over the rig's records.
func (r *podUpdateRig) readiesAsTheBootBinds() {
	r.sup.OnDurableState(podUpdateWorkflow(r.pool, r.records, r.clock, r.log).claimDurableState)
}

// aWorkerWithItsPhasesTask is the implementer of aSilentPhaseWorker's fixture on a rig whose ready
// is a workflow fact, sent its phase's resume task, as the start that put it back to work sends
// it, which reaches its connection: the assignment it holds when the round opens. It answers the
// task.
func aWorkerWithItsPhasesTask(t *testing.T) (*podUpdateRig, string) {
	t.Helper()
	rig := aSilentPhaseWorker(t)
	rig.readiesAsTheBootBinds()
	worker := claim.RoleImplementer
	task := resumeTaskOf(t, rig.pool, rig.engine, podUpdateIssue)
	start := record.SuperviseRequest{Op: "start", Tree: podUpdateIssue, Role: worker, Generation: 1,
		Phase: phase.Implementing, Task: task, Entry: silenceEntry, ResumeTask: true, ResendEntry: true}
	row := mustOutboxRow(t, podUpdateIssue, start, rig.clock.Now())
	if err := store.Transact(rig.ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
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

// answersInsideItsTask is role's turn taking the task it holds, the round opening over its pod
// (open, then the sweep), the worker answering the round from inside that turn, and the turn's end,
// which retires the task though the phase is not complete.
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

// replacedAndBack is the round replacing role's pod once role has answered, the round's end, and
// the worker's new process in the pod that replaced it, registered and ready.
func (r *podUpdateRig) replacedAndBack(role claim.Role) {
	r.t.Helper()
	r.awaitReplacement(1, "once the worker had answered")
	r.awaitSwept(role, "its round to end with the pod", func(c supervise.Claim) bool { return c.UpdateRound == "" })
	r.reportsNothingRunning(role)
	r.displacedInto(role, podUpdateReplacementPod)
}

// silenceNoticesOf is every notice of the silence repair the outbox holds (workflow's
// workerSilentNotice).
func (r *podUpdateRig) silenceNoticesOf() []record.Notice {
	r.t.Helper()
	var silent []record.Notice
	for _, notice := range r.silenceNotices() {
		if notice.Kind == "worker-silent" {
			silent = append(silent, notice)
		}
	}
	return silent
}

func TestAReplacedPhaseWorkerGetsItsUnfinishedTaskOnceWhenItsNewProcessIsReady(t *testing.T) {
	t.Parallel()
	rig, task := aWorkerWithItsPhasesTask(t)
	worker := claim.RoleImplementer
	rig.answersInsideItsTask(worker, func() { rig.drifts(podUpdateDrift) })
	rig.replacedAndBack(worker)
	conn := rig.workers[worker]

	// The clock has not moved: what reaches the new process is the ready's, not the silence sweep's.
	testwait.Eventually(t, "the ready to queue the worker's task", func() bool { return len(rig.starts()) > 0 })
	rig.drain()
	testwait.Eventually(t, "the worker's task to reach its new process", func() bool { return len(conn.Prompts()) > 0 })
	if sent := conn.Prompts(); len(sent) != 1 || sent[0].Message != task {
		t.Fatalf("the new process was sent %+v, want the one prompt of the task the worker held, %q", sent, task)
	}

	// The silence sweep a bound later finds a worker that holds its task, and sends nothing more.
	rig.clock.advance(podUpdateSilence + time.Minute)
	rig.sweepForSilence()
	rig.drain()
	rig.settle(worker)
	if sent := conn.Prompts(); len(sent) != 1 {
		t.Fatalf("the new process was sent %d prompts once the silence sweep ran, want the one task: %+v", len(sent), sent)
	}
	if silent := rig.silenceNoticesOf(); len(silent) != 0 {
		t.Fatalf("the architect was told %+v, want no silence notice: the worker was given its task when it was ready", silent)
	}
}

// A round can end after the task's turn ends but before its prompt result arrives. That result
// must not certify a task the worker stopped in order to answer the round.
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
}

// The API answer can arrive before the shim's turn-start frame. The task was already prompted,
// so the later result cannot certify that it completed uninterrupted.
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
		delivery := rig.claimOf(worker).Pending.ID
		rig.handle(worker, supervise.StreamTurnStart{Claim: token})
		rig.handle(worker, supervise.StreamTurnEnd{Claim: token})
		rig.handle(worker, supervise.StreamPromptResult{Claim: token, DeliveryID: delivery, AgentInvoked: true, Status: "completed"})
		rig.awaitClaim(worker, "the completed assignment to retire", func(c supervise.Claim) bool { return c.Pending == nil })
		before, found, err := rig.st.ReadClaim(rig.ctx, token)
		if err != nil || !found || !before.CompletedPhase.Matches(before.Session, 1, phase.Implementing, "", silenceEntry, before.WorkRevision) {
			t.Fatalf("before the answer, stored claim = %+v, found %v, error %v; want the current completion", before, found, err)
		}
		rig.drifts(podUpdateDrift)
		rig.tick()
		rig.awaitRound(worker, podUpdateRound)
		rig.signal(worker, "a1b2c3d")
		after, found, err := rig.st.ReadClaim(rig.ctx, token)
		if err != nil || !found || after.Pending != nil || after.WorkRevision != before.WorkRevision ||
			after.CompletedPhase != before.CompletedPhase ||
			!after.CompletedPhase.Matches(after.Session, 1, phase.Implementing, "", silenceEntry, after.WorkRevision) {
			t.Fatalf("after the answer, stored claim = %+v, found %v, error %v; want the unchanged current completion %+v",
				after, found, err, before.CompletedPhase)
		}
	})
}

// A boot resume remains leased while a replacement session registers and the silence sweep runs.
func TestBootResumeHeldWhileFreshSessionGoesSilent(t *testing.T) {
	t.Parallel()
	rig, task := aWorkerWithItsPhasesTask(t)
	if task == "" {
		t.Fatal("the phase task is empty, so the prompt check cannot identify it")
	}
	worker := claim.RoleImplementer
	token := rig.tokens[worker]
	delivery := rig.claimOf(worker).Pending.ID
	rig.handle(worker, supervise.StreamTurnStart{Claim: token})
	rig.handle(worker, supervise.StreamTurnEnd{Claim: token})
	rig.handle(worker, supervise.StreamPromptResult{Claim: token, DeliveryID: delivery, AgentInvoked: true, Status: "completed"})
	rig.awaitClaim(worker, "the completed assignment to retire", func(c supervise.Claim) bool {
		return c.Pending == nil && c.CompletedPhase.Session != ""
	})
	rig.reportsNothingRunning(worker)
	rig.handle(worker, supervise.RequestSuspend{Claim: token, By: supervise.SuspendedByDaemon, NeverHold: true})
	rig.awaitClaim(worker, "the daemon suspension to land", func(c supervise.Claim) bool { return c.State == supervise.StateSuspended })
	engine := rig.engine
	rig = rig.restart()
	rig.engine = engine
	rig.readiesAsTheBootBinds()
	rig.rt.ScriptResume(fake.SpawnResult{Err: runtime.ErrSessionFileMissing})
	rig.rt.ScriptSpawn(fake.SpawnResult{Locator: *podUpdateLocator(token, podUpdateIssue, podUpdateReplacementPod)})
	if _, err := intake.ApplyFact(rig.ctx, rig.pool, "daemon", "boot-silence-race", intake.DaemonBooted{Boot: 1}, engine); err != nil {
		t.Fatalf("apply the daemon boot: %v", err)
	}
	var bootRow int64
	if err := rig.pool.QueryRow(rig.ctx, `select id from outbox where issue=$1 and kind='supervise'
		and payload->>'op'='start' and payload->>'role'=$2 and payload->>'ruleResume'='true'`,
		podUpdateIssue, string(worker)).Scan(&bootRow); err != nil {
		t.Fatalf("read the boot resume row: %v", err)
	}
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	t.Cleanup(unblock)
	runner := &outbox{pool: rig.pool, records: rig.records, project: podUpdateProject, dispatchProject: "LEGION",
		supervisor: rig.sup, trees: rig.st, notices: &outboxPublisher{}, log: quietLogger(), now: rig.clock.Now,
		failFinish: func(row record.OutboxRow) error {
			if row.ID == bootRow {
				close(entered)
				<-release
			}
			return nil
		},
	}
	done := make(chan error, 1)
	go func() { done <- runner.RunOnce(store.ForConcurrentWorker(context.Background())) }()
	select {
	case <-entered:
	case err := <-done:
		t.Fatalf("the boot row finished without reaching its barrier: %v", err)
	case <-time.After(30 * time.Second):
		t.Fatal("the boot row did not reach its finish barrier")
	}
	var leased bool
	if err := rig.pool.QueryRow(rig.ctx, `select coalesce(lease_token, '') <> '' from outbox where id=$1`, bootRow).Scan(&leased); err != nil || !leased {
		t.Fatalf("the boot row lease is %v, error %v; want it held while the session registers", leased, err)
	}
	generation := rig.claimOf(worker).Generation
	for _, ev := range []supervise.Event{
		supervise.StreamHello{Claim: token, Generation: generation},
		supervise.RequestRegister{Claim: token, Generation: generation, Session: "ses-boot-fresh", SessionFile: "/sessions/boot-fresh.jsonl",
			CapabilityHash: []byte(worker), PluginContract: api.DaemonAPIVersion()},
		supervise.RequestReady{Claim: token, Generation: generation, Session: "ses-boot-fresh"},
	} {
		rig.handle(worker, ev)
	}
	rig.awaitClaim(worker, "the fresh session to register", func(c supervise.Claim) bool {
		return c.State == supervise.StateReady && c.Session == "ses-boot-fresh"
	})
	rig.clock.advance(podUpdateSilence + time.Minute)
	rig.sweepForSilence()
	unblock()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("finish the boot row: %v", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the boot row did not finish after its barrier opened")
	}
	rig.drain()
	conn := rig.workers[worker]
	testwait.Eventually(t, "the fresh session to receive its phase task", func() bool { return len(conn.Prompts()) > 0 })
	sent := conn.Prompts()
	if len(sent) != 1 || !strings.HasSuffix(sent[0].Message, task) {
		t.Fatalf("the fresh session received %+v, want exactly one phase task %q", sent, task)
	}
}

// A completed assignment does not turn a worker waiting on another issue into a silent one,
// and it does not stop the silence repair once that wait has ended.
func TestCompletedAssignmentPreservesExternalWaitAndSilenceRepair(t *testing.T) {
	t.Parallel()
	rig, _ := aWorkerWithItsPhasesTask(t)
	worker := claim.RoleImplementer
	token := rig.tokens[worker]
	delivery := rig.claimOf(worker).Pending.ID
	rig.handle(worker, supervise.StreamTurnStart{Claim: token})
	rig.handle(worker, supervise.StreamTurnEnd{Claim: token})
	rig.handle(worker, supervise.StreamPromptResult{Claim: token, DeliveryID: delivery, AgentInvoked: true, Status: "completed"})
	rig.awaitClaim(worker, "the completed assignment to retire", func(c supervise.Claim) bool {
		return c.Pending == nil && c.CompletedPhase.Session != ""
	})
	rig.reportsNothingRunning(worker)
	rig.waitsOn(silenceBlocker)
	rig.goesQuiet(worker)
	before := len(rig.workers[worker].Prompts())
	rig.sweepForSilence()
	if starts := rig.starts(); len(starts) != 0 {
		t.Fatalf("a worker waiting on another issue received starts %+v, want none", starts)
	}
	rig.waitEnds(silenceBlocker)
	rig.sweepForSilence()
	rig.drain()
	assertPromptedWithItsPhasesTask(t, rig, rig.workers[worker], before)
	if pending := rig.claimOf(worker).Pending; pending == nil || !pending.PhaseAssignment {
		t.Fatalf("the silence repair left %+v, want an active phase assignment", pending)
	}
}

func TestAReplacedPhaseWorkerWhosePhaseIsOverIsSentNothing(t *testing.T) {
	t.Parallel()
	rig, _ := aWorkerWithItsPhasesTask(t)
	worker := claim.RoleImplementer
	rig.answersInsideItsTask(worker, func() { rig.drifts(podUpdateDrift) })
	// The worker's phase is over: the workflow moves the issue on to testing, which the tester
	// works, while the round replaces the pod.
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

func TestAnUpdateThatKeepsItsPodSendsItsWorkerNothing(t *testing.T) {
	t.Parallel()
	rig, _ := aWorkerWithItsPhasesTask(t)
	worker := claim.RoleImplementer
	conn := rig.workers[worker]
	// The read before the replacement finds a commit that no branch or tag on origin holds, in the
	// round the project's controller asks for, the one round that does not break the pod: the round
	// keeps the pod (roundKeeps).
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
