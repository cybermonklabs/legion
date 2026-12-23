package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	planwords "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

const (
	silenceEntry     int64 = 2
	silenceEntryTask       = "Implement LEGION-207 again: the tester failed the round before."
)

func silentWorker(role claim.Role) podUpdateRole {
	worker := readyWorker(role)
	worker.serving = 1
	worker.given = silenceEntry
	return worker
}

func (r *podUpdateRig) assigns(role claim.Role, entry int64) {
	r.t.Helper()
	token := r.tokens[role]
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := r.records.PutPhase(r.ctx, tx, record.PhaseRow{Issue: podUpdateIssue, Role: role, Claim: token}); err != nil {
			return err
		}
		if entry > 0 {
			_, err := recordtest.SeedEntry(r.ctx, tx, r.records, podUpdateIssue, role, record.RunEntry{Entry: entry, Task: silenceEntryTask}, podUpdateStart)
			return err
		}
		return nil
	}); err != nil {
		r.t.Fatalf("record the phase row of the %s: %v", role, err)
	}
}

func (r *podUpdateRig) stepped(role claim.Role) {
	r.t.Helper()
	known, err := r.st.PutClaimStep(r.ctx, r.tokens[role], supervise.StepRecord{TurnStartedAt: r.clock.Now()})
	if err != nil || !known {
		r.t.Fatalf("record a step of the %s: known %v, %v", role, known, err)
	}
}

func (r *podUpdateRig) lastStep(role claim.Role) time.Time {
	r.t.Helper()
	step, err := r.sup.Step(r.ctx, r.tokens[role])
	if err != nil {
		r.t.Fatalf("read the step record of the %s: %v", role, err)
	}
	return step.LastStep()
}

func (r *podUpdateRig) goesQuiet(role claim.Role) {
	r.t.Helper()
	token := r.tokens[role]
	r.handle(role, supervise.StreamTurnStart{Claim: token})
	r.handle(role, supervise.StreamTurnEnd{Claim: token})
	r.awaitClaim(role, "its turn to end", func(c supervise.Claim) bool { return c.State != supervise.StateWorking })
	r.clock.advance(podUpdateSilence + time.Minute)
}

func (r *podUpdateRig) sweepForSilence() {
	r.t.Helper()
	claims, err := r.sup.EveryClaimOfProject(r.ctx)
	if err != nil {
		r.t.Fatalf("read the claims for the sweep: %v", err)
	}
	r.s.tellSilentPhaseWorkers(r.ctx, claims)
}

func (r *podUpdateRig) appliesASilenceOf(role claim.Role) {
	r.t.Helper()
	c := r.claimOf(role)
	last := r.lastStep(role)
	if err := r.s.applySweepFacts(r.ctx, []sweptFact{{
		ID: workerSilentEventID(c.Token, c.Generation, last),
		Fact: intake.WorkerSilent{Issue: podUpdateIssue, Role: role, Generation: c.ServingRun(),
			LastStep: last, Bound: podUpdateSilence},
	}}); err != nil {
		r.t.Fatalf("apply the silence of the %s: %v", role, err)
	}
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

func (r *podUpdateRig) starts() []record.SuperviseRequest {
	r.t.Helper()
	var requests []record.SuperviseRequest
	for _, row := range r.rows(record.OutboxKindSupervise) {
		var request record.SuperviseRequest
		if err := json.Unmarshal(row.Payload, &request); err != nil {
			r.t.Fatalf("decode supervise row %d: %v", row.ID, err)
		}
		requests = append(requests, request)
	}
	return requests
}

func (r *podUpdateRig) silenceNotices() []record.Notice {
	r.t.Helper()
	var notices []record.Notice
	for _, row := range r.rows(record.OutboxKindNotice) {
		var notice record.Notice
		if err := json.Unmarshal(row.Payload, &notice); err != nil {
			r.t.Fatalf("decode notice row %d: %v", row.ID, err)
		}
		if row.Issue != podUpdateIssue {
			r.t.Fatalf("notice %d is on %s, want %s", row.ID, row.Issue, podUpdateIssue)
		}
		notices = append(notices, notice)
	}
	return notices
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

func aSilentPhaseWorker(t *testing.T, beside ...podUpdateRole) *podUpdateRig {
	t.Helper()
	rig := newPodUpdateRig(t, append([]podUpdateRole{silentWorker(claim.RoleImplementer)}, beside...)...)
	rig.assigns(claim.RoleImplementer, silenceEntry)
	return rig
}

func assertPromptedWithItsPhasesTask(t *testing.T, rig *podUpdateRig, conn *fake.Conn, before int) {
	t.Helper()
	want := resumeTaskOf(t, rig.pool, rig.engine, podUpdateIssue)
	testwait.Eventually(t, "the silent worker to be prompted with its phase's task", func() bool {
		return len(conn.Prompts()) > before
	})
	sent := conn.Prompts()[before:]
	if len(sent) != 1 || sent[0].Message != want {
		t.Fatalf("the silent worker was sent %+v, want the one prompt %q", sent, want)
	}
}

func (r *podUpdateRig) takesRelaunchSentence(role claim.Role, says string) {
	r.t.Helper()
	token, conn := r.tokens[role], r.workers[role]
	testwait.Eventually(r.t, "the relaunched "+string(role)+" to be sent the relaunch's sentence", func() bool {
		return len(conn.Prompts()) > 0
	})
	prompts := conn.Prompts()
	sent := prompts[len(prompts)-1]
	if held := r.claimOf(role).Pending; held == nil || !held.Relaunch() || held.ID != sent.DeliveryID || !strings.Contains(sent.Message, says) {
		r.t.Fatalf("the relaunched %s holds %+v and was sent %+v, want the relaunch's sentence saying %q", role, held, sent, says)
	}
	r.awaitClaim(role, "the relaunch's sentence to be acknowledged", func(c supervise.Claim) bool {
		return c.Pending != nil && !c.Pending.DeliveredAt.IsZero()
	})
	r.handle(role, supervise.StreamTurnStart{Claim: token})
	r.endTurn(role, sent.DeliveryID)
	r.awaitClaim(role, "the sentence's turn to retire its delivery", func(c supervise.Claim) bool {
		return c.Pending == nil && c.State == supervise.StateIdle && c.EndedWork.Told
	})
}

// A phase worker whose pod was replaced, and whose ready gave it nothing, comes back with its
// session and nothing to do: the round that replaced the pod retired every task it held, the pod
// round is over, and no timer of the daemon's and none of the worker's own process will prompt it
// again. This rig binds no ready as a workflow fact, so the ready that gives such a worker its
// task when its new process is ready
// (TestAReplacedPhaseWorkerGetsItsUnfinishedTaskOnceWhenItsNewProcessIsReady) gives it nothing
// here, and the sweep is the backstop that finds it. Every link of the chain is asserted here, not
// only the last: the fact writes the start row, the lifecycle lane carries that row's task to the
// worker's connection, and the turn that task starts moves the claim from ready to working. The
// other half of that truth — that the end of the round itself prompts nobody — is
// TestPodUpdateTellsItsWorkerNothingHoweverTheRoundEnds.
//
// Beside the silent worker stands one the sweep must leave alone: the issue's tester, which
// went through the same round and stepped inside the bound, so it is a worker of the same pod,
// up, between turns and holding nothing, differing from the silent one in the silence itself
// and in the phase its role works. It is prompted nothing, which is what holds the sweep to the
// one claim it is owed: a pass that read a pod and prompted the workers in it — for the drift
// that pod carried, or for the silence of the one worker beside them — would prompt this one
// too, and its architect would get a task for work no worker of its phase is doing.
//
// The silence itself is read at the end, put to the one claim of this issue it can decide,
// which is the issue's own phase worker. The sweep judges the silence before it mints anything
// (tellSilentPhaseWorkers), so no fact a sweep writes can name a worker that is not silent; the
// handler re-reads the record and asks the rule again with the moment the fact carries, and
// that is where a rule with the silence term dropped sends a second task to a worker that has
// stepped this moment (workflow.SilentPhaseWorker's last term, workflow.(*Engine).workerSilent).
func TestSilentPhaseWorkerGetsItsTaskAgainAfterAPodReplacement(t *testing.T) {
	t.Parallel()
	worker, healthy := claim.RoleImplementer, claim.RoleTester
	rig := aSilentPhaseWorker(t, readyWorker(healthy))
	token := rig.tokens[worker]
	rig.drifts(podUpdateDrift)
	rig.tick()
	for _, role := range []claim.Role{worker, healthy} {
		rig.awaitRound(role, podUpdateRound)
		rig.handle(role, supervise.StreamTurnStart{Claim: rig.tokens[role]})
		rig.signal(role, "a1b2c3d")
		rig.handle(role, supervise.StreamTurnEnd{Claim: rig.tokens[role]})
	}
	rig.awaitReplacement(1, "once both its workers had answered")
	rig.awaitSwept(worker, "its round to end with the pod", func(c supervise.Claim) bool { return c.UpdateRound == "" })
	rig.reportsNothingRunning(worker)
	rig.displacedInto(worker, podUpdateReplacementPod)
	conn, beside := rig.workers[worker], rig.workers[healthy]
	before, besideBefore := len(conn.Prompts()), len(beside.Prompts())
	rig.clock.advance(podUpdateSilence + time.Minute)
	rig.stepped(healthy)

	rig.sweepForSilence()

	want := []record.SuperviseRequest{{Op: "start", Tree: podUpdateIssue, Role: worker, Generation: 1, Phase: phase.Implementing,
		PlanTask: planwords.DefaultTask, Agent: (planwords.Agent{Task: planwords.DefaultTask, Place: 2}).ID(),
		Task: resumeTaskOf(t, rig.pool, rig.engine, podUpdateIssue), Entry: silenceEntry, ResumeTask: true, ResendEntry: true, NeedsSlot: true}}
	if got := rig.starts(); len(got) != 1 || got[0] != want[0] {
		t.Fatalf("the supervise rows of %s = %+v, want %+v: the worker comes back on one start row carrying its phase's resume task",
			podUpdateIssue, got, want)
	}

	rig.drain()

	assertPromptedWithItsPhasesTask(t, rig, conn, before)
	if sent := beside.Prompts()[besideBefore:]; len(sent) != 0 {
		t.Fatalf("the %s was sent %+v, want nothing: it stepped inside the bound, and nothing of this sweep is owed to a worker that is not silent",
			healthy, sent)
	}
	if c := rig.claimOf(worker); c.State != supervise.StateReady || c.Pending == nil {
		t.Fatalf("the worker is %s holding %+v, want it ready holding the task the start row carried", c.State, c.Pending)
	}
	sent := rig.claimOf(worker).Pending.ID
	rig.handle(worker, supervise.StreamTurnStart{Claim: token})
	rig.awaitClaim(worker, "the turn its task started", func(c supervise.Claim) bool { return c.State == supervise.StateWorking })

	rig.endTurn(worker, sent)
	rig.awaitClaim(worker, "the task the repair sent to retire with its turn",
		func(c supervise.Claim) bool { return c.Pending == nil })
	rows, notices := rig.starts(), rig.silenceNotices()

	rig.appliesASilenceOf(worker)

	if got := rig.starts(); len(got) != len(rows) {
		t.Fatalf("the supervise rows of %s = %+v, want the %+v the repair left: the worker stepped this moment, and a second task would be the one its architect must never get",
			podUpdateIssue, got, rows)
	}
	if got := rig.silenceNotices(); len(got) != len(notices) {
		t.Fatalf("the notices of %s = %+v, want the %+v the repair left: a worker that has just stepped is no silence to tell anyone of",
			podUpdateIssue, got, notices)
	}
}

// The same worker, with no update round anywhere in the story: its process was reported gone and
// the daemon started it again in another pod, which is how a pod that went for a failure of its
// own takes its workers with it. This is the half of the fleet a rule keyed on the update round
// would never see, and the sweep reads it from the claim alone.
func TestSilentPhaseWorkerGetsItsTaskAgainWithNoUpdateRound(t *testing.T) {
	t.Parallel()
	rig := aSilentPhaseWorker(t)
	worker := claim.RoleImplementer
	rig.goesQuiet(worker)
	rig.reportsNothingRunning(worker)
	rig.displacedInto(worker, podUpdateReplacementPod)
	conn := rig.workers[worker]
	before := len(conn.Prompts())
	if c := rig.claimOf(worker); c.UpdateRound != "" {
		t.Fatalf("the worker is in the round %q, which this case is the absence of", c.UpdateRound)
	}

	rig.sweepForSilence()
	rig.drain()

	assertPromptedWithItsPhasesTask(t, rig, conn, before)
	if pending := rig.claimOf(worker).Pending; pending == nil || !pending.PhaseAssignment || pending.PhaseAssignmentEntry != silenceEntry {
		t.Fatalf("the silence repair left %+v, want a phase assignment of entry %d", pending, silenceEntry)
	}
}

// The architect of the issue is the one reader that can act on a worker nothing will prompt, so
// one silence writes it one notice, and the notice carries the whole record the daemon read:
// which issue and role, the phase, the moment of the last step, how long the silence has stood,
// and what the daemon did about it. An operator reads the other half, so the same record goes to
// the daemon's log beside the notice.
func TestSilentPhaseWorkerIsToldToItsArchitect(t *testing.T) {
	t.Parallel()
	rig := aSilentPhaseWorker(t)
	worker := claim.RoleImplementer
	last := rig.clock.Now().UTC()
	rig.goesQuiet(worker)

	rig.sweepForSilence()

	notices := rig.silenceNotices()
	if len(notices) != 1 {
		t.Fatalf("the notices of %s = %+v, want the one its architect is owed", podUpdateIssue, notices)
	}
	notice := notices[0]
	if notice.Kind != "worker-silent" || notice.Role != worker || notice.Phase != phase.Implementing {
		t.Fatalf("the notice is %+v, want a worker-silent notice of the implementer of implementing", notice)
	}
	for _, part := range []string{podUpdateIssue, string(worker), string(phase.Implementing),
		last.Format(time.RFC3339), (podUpdateSilence + time.Minute).String(),
		fmt.Sprintf("phase entry %d", silenceEntry)} {
		if !strings.Contains(notice.Reason, part) {
			t.Errorf("the notice's reason %q names no %q, which its architect needs to act on it", notice.Reason, part)
		}
	}

	publisher := rig.drain()

	architect := mustClaimToken(t, podUpdateIssue, claim.RoleArchitect)
	topics := publisher.topics()
	if len(topics) != 1 || topics[0] != notify.RoleTopicPrefix+string(architect) {
		t.Fatalf("the notice was published to %v, want the one topic of %s", topics, architect)
	}
	lines := loggedLines(t, rig.logs.String(), "a phase worker nothing will prompt was found silent")
	if len(lines) != 1 {
		t.Fatalf("the daemon logged the silence %d times, want once: %+v", len(lines), lines)
	}
	if lines[0]["record"] != notice.Reason {
		t.Errorf("the log's record is %q, want the notice's own %q: the two halves are one record", lines[0]["record"], notice.Reason)
	}
}

// A phase worker whose run names no entry is resumed at none, as every start of a claim level with
// its entry is, and a silence whose repair the store refused is told to nobody at
// all. The notice, the start row and the mark that the fact was applied commit together, so a
// notice saying the start row was written is a notice whose start row is there, and a repair
// that failed leaves the fact unapplied for the next sweep to read again (workflow's
// workerSilent).
func TestSilentPhaseWorkerWhoseRepairTheRecordShapesOrRefuses(t *testing.T) {
	t.Parallel()
	t.Run("the phase row names no entry", func(t *testing.T) {
		rig := newPodUpdateRig(t, silentWorker(claim.RoleImplementer))
		rig.assigns(claim.RoleImplementer, 0)
		rig.goesQuiet(claim.RoleImplementer)

		rig.sweepForSilence()

		notices := rig.silenceNotices()
		if len(notices) != 1 {
			t.Fatalf("the notices of %s = %+v, want the one its architect is owed", podUpdateIssue, notices)
		}
		if !strings.Contains(notices[0].Reason, "wrote the start row that sends the phase's task again") {
			t.Errorf("the notice's reason %q does not say the daemon wrote the start row", notices[0].Reason)
		}
		if strings.Contains(notices[0].Reason, "phase entry") {
			t.Errorf("the notice's reason %q names an entry the worker's run does not hold", notices[0].Reason)
		}
		want := []record.SuperviseRequest{{Op: "start", Tree: podUpdateIssue, Role: claim.RoleImplementer, Generation: 1, Phase: phase.Implementing,
			PlanTask: planwords.DefaultTask, Agent: (planwords.Agent{Task: planwords.DefaultTask, Place: 2}).ID(),
			Task: resumeTaskOf(t, rig.pool, rig.engine, podUpdateIssue), ResumeTask: true, ResendEntry: true, NeedsSlot: true}}
		if got := rig.starts(); len(got) != 1 || got[0] != want[0] {
			t.Fatalf("the supervise rows of %s = %+v, want %+v: a run naming no entry is resumed at none",
				podUpdateIssue, got, want)
		}
	})

	t.Run("the store refuses the start row", func(t *testing.T) {
		rig := aSilentPhaseWorker(t)
		rig.refusesTheStartRow()
		rig.goesQuiet(claim.RoleImplementer)
		last := rig.lastStep(claim.RoleImplementer)

		rig.sweepForSilence()

		if got := rig.starts(); len(got) != 0 {
			t.Fatalf("the supervise rows of %s = %+v, want none: the store refused the one the repair wrote", podUpdateIssue, got)
		}
		if notices := rig.silenceNotices(); len(notices) != 0 {
			t.Fatalf("the notices of %s = %+v, want none: a notice saying the task was sent again would be the last word on a repair that failed",
				podUpdateIssue, notices)
		}
		id := workerSilentEventID(rig.tokens[claim.RoleImplementer], rig.claimOf(claim.RoleImplementer).Generation, last)
		applied, err := intake.Applied(rig.ctx, rig.pool, terminalSource, []string{id})
		if err != nil {
			t.Fatalf("read whether the silence is applied: %v", err)
		}
		if applied[id] {
			t.Fatalf("the silence %s is recorded as applied, so no later sweep would read it again; the repair it stands for never happened", id)
		}

		rig.s.applySweepFacts = podUpdateWorkflow(rig.pool, rig.records, rig.clock, rig.log).applySweepFacts
		rig.sweepForSilence()

		if got := rig.starts(); len(got) != 1 {
			t.Fatalf("the supervise rows of %s = %+v, want the one the retry wrote", podUpdateIssue, got)
		}
		if applied, err = intake.Applied(rig.ctx, rig.pool, terminalSource, []string{id}); err != nil || !applied[id] {
			t.Fatalf("the silence %s is applied = %v (%v), want it recorded as applied by the sweep that repaired it", id, applied[id], err)
		}
	})
}

// One silence tells the architect one time, however many of the minute's sweeps read it: the
// fact's identity is the claim token, its launch and the moment of the last step
// (workerSilentEventID), and a duplicate applies nothing. A worker that steps and then goes
// silent again is a second silence, with a moment of its own, and it is told again. That is R5
// of dispatch://INFRA-3163.
//
// What stops the second notice is the identity and nothing else, and it stops it twice before
// any handler runs: the sweep's own read of which ids this daemon has applied
// (applySweepFacts) passes the id over, and ApplyFact answers Duplicate from its processed
// mark before the handler loop. The start row the repair left would refuse it too, where a
// handler reached it, but no handler of the second sweep ever does. What this test proves
// beside the one notice is the other direction: a worker which moves and falls silent again is
// a silence of its own, with a moment of its own, and is told again.
func TestSilentPhaseWorkerIsToldOncePerSilence(t *testing.T) {
	t.Parallel()
	t.Run("the silence the daemon repaired", func(t *testing.T) {
		rig := aSilentPhaseWorker(t)
		worker := claim.RoleImplementer
		first := rig.clock.Now().UTC()
		rig.goesQuiet(worker)

		rig.sweepForSilence()
		rig.sweepForSilence()

		notices := rig.silenceNotices()
		if len(notices) != 1 || !strings.Contains(notices[0].Reason, first.Format(time.RFC3339)) {
			t.Fatalf("two sweeps over one silence wrote %+v, want the one notice of the silence that began at %s",
				notices, first.Format(time.RFC3339))
		}

		rig.drain()
		rig.awaitClaim(worker, "the task the repair sent", func(c supervise.Claim) bool { return c.Pending != nil })
		sent := rig.claimOf(worker).Pending.ID
		second := rig.clock.Now().UTC()
		rig.handle(worker, supervise.StreamTurnStart{Claim: rig.tokens[worker]})
		rig.endTurn(worker, sent)
		rig.awaitClaim(worker, "the task to retire with its turn", func(c supervise.Claim) bool { return c.Pending == nil })
		if last := rig.lastStep(worker); !last.Equal(second) {
			t.Fatalf("the claim's last step is %s, want the turn it has just taken at %s", last, second)
		}
		rig.clock.advance(podUpdateSilence + time.Minute)

		rig.sweepForSilence()

		told := rig.silenceNotices()
		if len(told) != 1 || !strings.Contains(told[0].Reason, second.Format(time.RFC3339)) {
			t.Fatalf("the second silence left %+v in the outbox, want the one notice of the silence that began at %s: a worker that stepped and stopped again is told again",
				told, second.Format(time.RFC3339))
		}
	})
}

// Every reading that says there is nothing to do leaves the record exactly as it stood: no start
// row and no notice. Each case below differs from the silent worker in one term, and the term is
// what it proves. The first terms are the sweep's own, read off the live claim, and the rest are
// the handler's, read off the record inside the fact's transaction; a test here holds the chain
// to the answer either way, because what an architect must never get is a second task for work
// its worker already holds.
func TestSilentPhaseWorkerExits(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		roles []podUpdateRole
		quiet claim.Role
		set   func(*podUpdateRig)
	}{
		"the claim is in a turn": {
			set: func(r *podUpdateRig) {
				r.handle(claim.RoleImplementer, supervise.StreamTurnStart{Claim: r.tokens[claim.RoleImplementer]})
				r.awaitClaim(claim.RoleImplementer, "its turn to start",
					func(c supervise.Claim) bool { return c.State == supervise.StateWorking })
			},
		},
		"the claim holds a task it still works": {
			set: func(r *podUpdateRig) {
				r.handle(claim.RoleImplementer, supervise.RequestDeliver{Claim: r.tokens[claim.RoleImplementer],
					ID: "outbox:7", Task: "Carry on.", Phase: phase.Implementing, Generation: 1})
				r.awaitClaim(claim.RoleImplementer, "the task it holds",
					func(c supervise.Claim) bool { return c.Pending != nil })
			},
		},
		"the claim's session reported background work of its own": {
			set: func(r *podUpdateRig) {
				known, err := r.st.PutClaimActivity(r.ctx, r.tokens[claim.RoleImplementer], r.claimOf(claim.RoleImplementer).Generation, claim.SessionActivity{
					At:             r.clock.Now(),
					BackgroundWork: claim.BackgroundWork{Running: true, Kinds: []string{"async-job"}},
				})
				if err != nil || !known {
					r.t.Fatalf("report the background work of the implementer: known %v, %v", known, err)
				}
			},
		},
		"a start for the phase is already queued": {
			set: func(r *podUpdateRig) {
				resume := resumeTaskOf(r.t, r.pool, r.engine, podUpdateIssue)
				if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
					return workflow.StartOrOwe(r.ctx, tx, r.records, podUpdateIssue, record.SuperviseRequest{Op: "start",
						Tree: podUpdateIssue, Role: claim.RoleImplementer, Generation: 1, Phase: phase.Implementing,
						Task: resume, ResumeTask: true}, r.clock.Now())
				}); err != nil {
					r.t.Fatalf("queue the start that is already on its way: %v", err)
				}
			},
		},
		"the claim is in an update round": {
			set: func(r *podUpdateRig) {
				r.drifts(podUpdateDrift)
				r.tick()
				r.awaitRound(claim.RoleImplementer, podUpdateRound)
			},
		},
		"the issue is not at work": {
			set: func(r *podUpdateRig) { r.movesTo(phase.Held) },
		},
		"the merge its phase is for is already recorded": {
			roles: []podUpdateRole{silentWorker(claim.RoleMerger)},
			set: func(r *podUpdateRig) {
				r.movesTo(phase.Merging)
				r.recordsItsPullRequest(record.PullRequestMerged)
			},
		},
		"the role does not work the issue's phase": {
			roles: []podUpdateRole{silentWorker(claim.RoleTester)},
			quiet: claim.RoleTester,
		},
		"the claim is suspended": {
			roles: []podUpdateRole{suspendedWorker(claim.RoleImplementer, supervise.StateSuspended)},
		},
		"the claim has failed": {
			roles: []podUpdateRole{suspendedWorker(claim.RoleImplementer, supervise.StateFailed)},
		},
		"the claim is retired": {
			roles: []podUpdateRole{suspendedWorker(claim.RoleImplementer, supervise.StateRetired)},
		},
	} {
		t.Run(name, func(t *testing.T) {
			roles := tc.roles
			if roles == nil {
				roles = []podUpdateRole{silentWorker(claim.RoleImplementer)}
			}
			rig := newPodUpdateRig(t, roles...)
			quiet := tc.quiet
			if quiet == "" {
				quiet = roles[0].role
			}
			rig.assigns(quiet, silenceEntry)
			if tc.set != nil {
				tc.set(rig)
			}
			rig.stepped(quiet)
			rig.clock.advance(podUpdateSilence + time.Minute)
			before := rig.starts()

			rig.sweepForSilence()

			if got := rig.starts(); len(got) != len(before) {
				t.Errorf("the supervise rows of %s = %+v, want the %+v this case left: this reading says there is nothing to do",
					podUpdateIssue, got, before)
			}
			if notices := rig.silenceNotices(); len(notices) != 0 {
				t.Errorf("the notices of %s = %+v, want none: a reading that shows the worker needs nothing tells nobody",
					podUpdateIssue, notices)
			}
		})
	}
}

// The pass is nothing unless the sweep calls it, so this test starts the sweep itself, with a
// period a test can wait out, and holds one silent phase worker in front of it. It fails if the
// pass is written and never reached from the loop that rides every claim read (reconcileOrphans).
func TestReconcileOrphansSweepsForSilentPhaseWorkers(t *testing.T) {
	t.Parallel()
	rig := aSilentPhaseWorker(t)
	rig.goesQuiet(claim.RoleImplementer)
	rig.s.plan.orphanSweep = 10 * time.Millisecond
	ctx, cancel := context.WithCancel(rig.ctx)
	defer cancel()
	go rig.s.reconcileOrphans(pg.Worker(ctx, pg.ClassSupervise))

	testwait.Eventually(t, "the orphan sweep to tell the workflow of the silent phase worker", func() bool {
		return len(rig.starts()) > 0
	})

	if notices := rig.silenceNotices(); len(notices) != 1 {
		t.Fatalf("the notices of %s = %+v, want the one the sweep's own fact wrote", podUpdateIssue, notices)
	}
}

func suspendedWorker(role claim.Role, state supervise.ClaimState) podUpdateRole {
	worker := silentWorker(role)
	worker.state = state
	if state != supervise.StateSuspended {
		worker.inPod = false
	}
	if state == supervise.StateSuspended {
		worker.suspendedBy = supervise.SuspendedByOperator
	}
	return worker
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

func (r *podUpdateRig) recordsItsPullRequest(state record.PullRequestState) {
	r.t.Helper()
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return r.records.PutPullRequest(r.ctx, tx, record.PullRequest{State: state, Issue: podUpdateIssue,
			Repo: "acme/widgets", Number: 42, Branch: "legion/" + podUpdateIssue, HeadSHA: "head", Failing: []string{}})
	}); err != nil {
		r.t.Fatalf("record the pull request of %s as %s: %v", podUpdateIssue, state, err)
	}
}

func (r *podUpdateRig) refusesTheStartRow() {
	r.s.applySweepFacts = podUpdateWorkflow(r.pool, refusingStartStore{Store: r.records}, r.clock, r.log).applySweepFacts
}

var refusedStart = errors.New("the store refused the start row")

type refusingStartStore struct {
	record.Store
}

func (s refusingStartStore) Enqueue(ctx context.Context, tx pgx.Tx, row record.OutboxRow) error {
	if row.Kind == record.OutboxKindSupervise {
		return refusedStart
	}
	return s.Store.Enqueue(ctx, tx, row)
}

func (s refusingStartStore) EnqueueStart(ctx context.Context, tx pgx.Tx, row record.OutboxRow) error {
	if row.Kind == record.OutboxKindSupervise {
		return refusedStart
	}
	return s.Store.EnqueueStart(ctx, tx, row)
}

const podUpdateBackground = 4 * time.Hour

func aBackgroundStalledWorker(t *testing.T, beside ...podUpdateRole) *podUpdateRig {
	t.Helper()
	rig := aSilentPhaseWorker(t, beside...)
	rig.s.cfg.WorkerBackground = podUpdateBackground
	return rig
}

func (r *podUpdateRig) reportsBackgroundWork(role claim.Role, kinds ...string) time.Time {
	r.t.Helper()
	at := r.clock.Now().UTC()
	known, err := r.st.PutClaimActivity(r.ctx, r.tokens[role], r.claimOf(role).Generation, claim.SessionActivity{
		At:             at,
		BackgroundWork: claim.BackgroundWork{Running: true, Kinds: kinds},
	})
	if err != nil || !known {
		r.t.Fatalf("report the background work of the %s: known %v, %v", role, known, err)
	}
	return at
}

func (r *podUpdateRig) reportsNothingRunning(role claim.Role) {
	r.t.Helper()
	known, err := r.st.PutClaimActivity(r.ctx, r.tokens[role], r.claimOf(role).Generation, claim.SessionActivity{
		At: r.clock.Now().UTC()})
	if err != nil || !known {
		r.t.Fatalf("report that nothing of the %s runs: known %v, %v", role, known, err)
	}
}

// A worker waiting on background work of its own that has stood past the longer bound is named
// to its architect once and sent nothing at all. It is the worker the silence repair must leave
// alone — its session says work of its own is running, which no bound can tell from a job that
// hung — so the daemon tells and decides nothing, and that it told is no reason to prompt: the
// sweep reads the same claim for both halves in the same minute, and the start row the silence
// half would write is exactly what an architect must never get for a worker that is busy.
//
// A second sweep adds neither notice nor row: the fact's identity is the claim token, its launch
// and the moment the stretch of reports that each said the work runs began
// (workerBackgroundEventID), which no later report of the same work moves, and a duplicate applies
// nothing. That is R6 of dispatch://INFRA-3163.
func TestWorkerBackgroundStalledIsToldToItsArchitectOnceAndSentNothing(t *testing.T) {
	t.Parallel()
	rig := aBackgroundStalledWorker(t)
	worker := claim.RoleImplementer
	rig.goesQuiet(worker)
	conn := rig.workers[worker]
	before := len(conn.Prompts())
	reported := rig.reportsBackgroundWork(worker, "async-job", "subagent")
	rig.clock.advance(podUpdateBackground + time.Minute)

	rig.sweepForSilence()

	if got := rig.starts(); len(got) != 0 {
		t.Fatalf("the supervise rows of %s = %+v, want none: a worker whose session says work of its own is running is told of and never prompted",
			podUpdateIssue, got)
	}
	notices := rig.silenceNotices()
	if len(notices) != 1 {
		t.Fatalf("the notices of %s = %+v, want the one its architect is owed", podUpdateIssue, notices)
	}
	notice := notices[0]
	if notice.Kind != "worker-background-stalled" || notice.Role != worker || notice.Phase != phase.Implementing {
		t.Fatalf("the notice is %+v, want a worker-background-stalled notice of the implementer of implementing", notice)
	}
	for _, part := range []string{podUpdateIssue, string(worker), string(phase.Implementing), "async-job, subagent",
		reported.Format(time.RFC3339), (podUpdateBackground + time.Minute).String(),
		"sent that worker nothing and will send it nothing for this"} {
		if !strings.Contains(notice.Reason, part) {
			t.Errorf("the notice's reason %q names no %q, which its architect needs to act on it", notice.Reason, part)
		}
	}

	rig.sweepForSilence()

	if got, rows := rig.silenceNotices(), rig.starts(); len(got) != 1 || len(rows) != 0 {
		t.Fatalf("a second sweep over the same report left %+v and %+v, want the one notice and no row: one standing report is one telling",
			got, rows)
	}

	publisher := rig.drain()

	architect := mustClaimToken(t, podUpdateIssue, claim.RoleArchitect)
	topics := publisher.topics()
	if len(topics) != 1 || topics[0] != notify.RoleTopicPrefix+string(architect) {
		t.Fatalf("the notice was published to %v, want the one topic of %s", topics, architect)
	}
	if sent := conn.Prompts()[before:]; len(sent) != 0 {
		t.Fatalf("the worker was sent %+v, want nothing at all", sent)
	}
	lines := loggedLines(t, rig.logs.String(), "is waiting on background work that has stood past the bound")
	if len(lines) != 1 {
		t.Fatalf("the daemon logged the standing report %d times, want once: %+v", len(lines), lines)
	}
	if lines[0]["record"] != notice.Reason {
		t.Errorf("the log's record is %q, want the notice's own %q: the two halves are one record", lines[0]["record"], notice.Reason)
	}
}

// A report inside the bound earns nothing from either half of the sweep: the background half
// judges the report too young to name, and the silence half leaves every worker whose session
// reports work of its own alone, however old its last step is (workflow.SilentPhaseWorker). The
// worker here has been silent for longer than the silence bound and is waiting on a job that
// has run for minutes, which is the ordinary shape of a healthy worker.
func TestWorkerBackgroundInsideTheBoundTellsNobodyAndPromptsNobody(t *testing.T) {
	t.Parallel()
	rig := aBackgroundStalledWorker(t)
	worker := claim.RoleImplementer
	rig.goesQuiet(worker)
	reported := rig.reportsBackgroundWork(worker, "async-job")
	rig.clock.advance(podUpdateBackground - time.Minute)

	rig.sweepForSilence()

	if got := rig.starts(); len(got) != 0 {
		t.Fatalf("the supervise rows of %s = %+v, want none: the worker's own process ends the wait it reported",
			podUpdateIssue, got)
	}
	if notices := rig.silenceNotices(); len(notices) != 0 {
		t.Fatalf("the notices of %s = %+v, want none: the work it reported has not stood past the bound",
			podUpdateIssue, notices)
	}
	id := workerBackgroundEventID(rig.tokens[worker], rig.claimOf(worker).Generation, reported)
	applied, err := intake.Applied(rig.ctx, rig.pool, terminalSource, []string{id})
	if err != nil {
		t.Fatalf("read whether the report is applied: %v", err)
	}
	if applied[id] {
		t.Fatalf("the sweep applied %s for a report inside the bound; the bound is what this pass reads", id)
	}
}

// A session reports at the end of every turn and on each change of what it reads, so a job that
// runs for hours leaves a report a few minutes old at every sweep. The background bound is counted
// from the first report of the stretch that has said the work runs at every report since
// (supervise.Claim's ActivityBackgroundSince), so a worker whose session reports its job running
// every ten minutes is named to its architect once that job has run past the bound, as one
// deployment's implementer, which reported every 10 to 25 minutes for hours, never was: a bound
// read against the newest report is never reached. The notice names the moment the stretch began,
// and the sweeps after it add nothing, since the stretch and so the fact's identity are the same.
// The worker is told whether its agent is silent or takes a turn before each report, as an agent
// whose session reports at every turn's end does: such an agent is never past the silence bound,
// and the sweep judges its background work all the same.
//
// The control is the same reports with the work stopping two hours in: the session says nothing
// runs, and a minute later reports work running again. That report starts a stretch of its own,
// so nothing is told at the first stretch's start plus the bound, and the architect is told once
// the second stretch has run past the bound, of that stretch.
func TestWorkerBackgroundStalledCountsFromTheFirstReportOfItsStretch(t *testing.T) {
	t.Parallel()
	const every = 10 * time.Minute
	for _, tc := range []struct {
		name  string
		stops time.Duration
		steps bool
	}{
		{name: "work reported running every ten minutes"},
		{name: "work reported running at the end of a turn every ten minutes", steps: true},
		{name: "work that stops and starts again", stops: 2 * time.Hour},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := aBackgroundStalledWorker(t)
			worker := claim.RoleImplementer
			rig.goesQuiet(worker)
			first := rig.reportsBackgroundWork(worker, "async-job")
			since, stopped := first, false
			quietPastFirst := false
			for told := 0; told < 3; {
				rig.clock.advance(every)
				if tc.steps {
					rig.stepped(worker)
				}
				if tc.stops > 0 && !stopped && !rig.clock.Now().Before(first.Add(tc.stops)) {
					stopped = true
					rig.reportsNothingRunning(worker)
					rig.clock.advance(time.Minute)
					since = rig.reportsBackgroundWork(worker, "subagent")
				} else {
					rig.reportsBackgroundWork(worker, "async-job")
				}
				rig.sweepForSilence()

				now, notices := rig.clock.Now(), rig.silenceNotices()
				if !since.Add(podUpdateBackground).Before(now) {
					if len(notices) != 0 {
						t.Fatalf("the sweep at %s wrote %+v, want nothing: the stretch that began at %s has run %s, not past the %s bound",
							now, notices, since, now.Sub(since), podUpdateBackground)
					}
					quietPastFirst = quietPastFirst || first.Add(podUpdateBackground).Before(now)
					continue
				}
				if len(notices) != 1 || notices[0].Kind != "worker-background-stalled" ||
					!strings.Contains(notices[0].Reason, since.Format(time.RFC3339)) {
					t.Fatalf("the sweep at %s left %+v, want the one worker-background-stalled notice of the stretch that began at %s: the work has run %s, past the %s bound",
						now, notices, since, now.Sub(since), podUpdateBackground)
				}
				told++
			}
			if tc.stops > 0 && !quietPastFirst {
				t.Fatalf("no sweep past %s, the first stretch's start plus the bound, found the stretch that began again inside its own bound", first.Add(podUpdateBackground))
			}
			if got := rig.starts(); len(got) != 0 {
				t.Fatalf("the supervise rows of %s = %+v, want none: a worker whose session says work of its own runs is told of and never prompted",
					podUpdateIssue, got)
			}
		})
	}
}

// One stretch of background work is one telling, whatever readings the session sends while it
// runs, and a stretch that begins after the session said nothing runs is a telling of its own
// (workerBackgroundEventID). The work the first notice named goes on under another kind, so the
// session sends a new reading that still says work runs: that is the same stretch, and the
// architect is told nothing more, however long it runs. Then the work ends, the session says so,
// and other work begins: once that stretch has run past the bound, the architect is told of it. A
// fact keyed on the claim's last step, which a worker waiting on background work does not move
// either, would read that second telling as the first one's duplicate, and the architect would
// hear nothing of the job that is hanging now.
func TestWorkerBackgroundStalledIsToldAgainForAStretchThatBeganAgain(t *testing.T) {
	t.Parallel()
	rig := aBackgroundStalledWorker(t)
	worker := claim.RoleImplementer
	rig.goesQuiet(worker)
	first := rig.reportsBackgroundWork(worker, "async-job")
	rig.clock.advance(podUpdateBackground + time.Minute)

	rig.sweepForSilence()

	if notices := rig.silenceNotices(); len(notices) != 1 || !strings.Contains(notices[0].Reason, first.Format(time.RFC3339)) {
		t.Fatalf("the first sweep wrote %+v, want the one notice of the stretch that began at %s", notices, first.Format(time.RFC3339))
	}
	rig.drain()
	rig.reportsBackgroundWork(worker, "subagent")
	rig.clock.advance(podUpdateBackground + time.Minute)

	rig.sweepForSilence()

	if told := rig.silenceNotices(); len(told) != 0 {
		t.Fatalf("a new reading of the same stretch left %+v in the outbox, want nothing: the stretch that began at %s was told already",
			told, first.Format(time.RFC3339))
	}
	rig.reportsNothingRunning(worker)
	rig.clock.advance(time.Minute)
	second := rig.reportsBackgroundWork(worker, "subagent")
	rig.clock.advance(podUpdateBackground + time.Minute)

	rig.sweepForSilence()

	told := rig.silenceNotices()
	if len(told) != 1 || !strings.Contains(told[0].Reason, second.Format(time.RFC3339)) {
		t.Fatalf("the second stretch left %+v in the outbox, want the one notice of the stretch that began at %s: a stretch that began again is a telling of its own",
			told, second.Format(time.RFC3339))
	}
	if !strings.Contains(told[0].Reason, "subagent") {
		t.Errorf("the notice's reason %q does not name the kind the session reported second", told[0].Reason)
	}
	if got := rig.starts(); len(got) != 0 {
		t.Fatalf("the supervise rows of %s = %+v, want none: neither telling sends that worker anything", podUpdateIssue, got)
	}
}

// A merged root's merger whose own session's report of background work has stood past the bound
// tells nobody: the merge ends its phase (workflow.PhaseFinished), the root stands in merging
// until the daemon takes the merge, which moves it on to verifying (workflow's closeMerged), and an
// architect told of that worker's background work would be asked to decide about a worker of a
// phase that is over. The handler of this fact reads the same record the silence handler reads
// (workflow's phaseWorkerRecord), and this case holds that record to the exclusion for this fact
// too.
func TestWorkerBackgroundOfAMergedRootsMergerTellsNobody(t *testing.T) {
	t.Parallel()
	worker := claim.RoleMerger
	rig := newPodUpdateRig(t, silentWorker(worker))
	rig.s.cfg.WorkerBackground = podUpdateBackground
	rig.assigns(worker, silenceEntry)
	rig.movesTo(phase.Merging)
	rig.recordsItsPullRequest(record.PullRequestMerged)
	rig.goesQuiet(worker)
	rig.reportsBackgroundWork(worker, "async-job")
	rig.clock.advance(podUpdateBackground + time.Minute)

	rig.sweepForSilence()

	if got := rig.starts(); len(got) != 0 {
		t.Fatalf("the supervise rows of %s = %+v, want none: a merged root's merger is owed no turn", podUpdateIssue, got)
	}
	if notices := rig.silenceNotices(); len(notices) != 0 {
		t.Fatalf("the notices of %s = %+v, want none: the merge ended the phase whose worker the report is of",
			podUpdateIssue, notices)
	}
}

// A worker whose completion of its phase entry the workflow accepted is owed no turn
// (workflow.PhaseWorkerOwedTurn), and the background telling leaves it alone as the silence
// repair does: its architect would be asked to decide about work a finished worker is waiting
// on. The case differs from TestWorkerBackgroundStalledIsToldToItsArchitectOnceAndSentNothing in
// the completion moment of the worker's phase row alone.
func TestWorkerBackgroundOfARoleWhoseCompletionWasAcceptedTellsNobody(t *testing.T) {
	t.Parallel()
	rig := aBackgroundStalledWorker(t)
	worker := claim.RoleImplementer
	if err := store.Transact(rig.ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		return rig.records.PutPhase(rig.ctx, tx, record.PhaseRow{Issue: podUpdateIssue, Role: worker, Claim: rig.tokens[worker],
			CompletedAt: rig.clock.Now()})
	}); err != nil {
		t.Fatalf("record the completion of the %s: %v", worker, err)
	}
	rig.goesQuiet(worker)
	rig.reportsBackgroundWork(worker, "async-job")
	rig.clock.advance(podUpdateBackground + time.Minute)

	rig.sweepForSilence()

	if got := rig.starts(); len(got) != 0 {
		t.Fatalf("the supervise rows of %s = %+v, want none: a worker whose completion was accepted is owed no turn", podUpdateIssue, got)
	}
	if notices := rig.silenceNotices(); len(notices) != 0 {
		t.Fatalf("the notices of %s = %+v, want none: the worker the report is of has finished its phase entry",
			podUpdateIssue, notices)
	}
}

// The same worker, with one sweep more: the silence bound passes while the dead process's report
// still says its background task is running, so a sweep reads the worker as busy before the pod
// goes. That sweep must write nothing, since the worker is busy; and it must spend nothing
// either. The launch writes no step, so a silence keyed on the token and the last step alone,
// refused on the background term and marked applied by that sweep, would be the same id after
// the replacement, skipped as applied, and the worker never repaired nor its architect told.
// The sweep mints no silence fact for a claim whose report says work is running, and the id
// carries the claim's launch (workerSilentEventID), each of which closes that.
func TestSilentPhaseWorkerReadAsBusyBeforeItsPodWentGetsItsTaskAgain(t *testing.T) {
	t.Parallel()
	rig := aBackgroundStalledWorker(t)
	worker := claim.RoleImplementer
	token := rig.tokens[worker]
	rig.handle(worker, supervise.StreamTurnStart{Claim: token})
	rig.handle(worker, supervise.StreamTurnEnd{Claim: token})
	rig.awaitClaim(worker, "its turn to end", func(c supervise.Claim) bool { return c.State != supervise.StateWorking })
	rig.reportsBackgroundWork(worker, "claude-background-task")
	rig.clock.advance(podUpdateSilence + time.Minute)

	rig.sweepForSilence()

	if got := rig.starts(); len(got) != 0 {
		t.Fatalf("the supervise rows of %s = %+v, want none: the worker's own session says its background task is running", podUpdateIssue, got)
	}
	if notices := rig.silenceNotices(); len(notices) != 0 {
		t.Fatalf("the notices of %s = %+v, want none: the worker is busy and its report is inside the background bound", podUpdateIssue, notices)
	}

	rig.displacedInto(worker, podUpdateReplacementPod)
	rig.takesRelaunchSentence(worker, "Each Claude Code background task that you started stopped with that process.")
	conn := rig.workers[worker]
	before := len(conn.Prompts())
	rig.clock.advance(podUpdateSilence + time.Minute)

	rig.sweepForSilence()

	if got := rig.starts(); len(got) != 1 || got[0].Op != "start" || got[0].Task != resumeTaskOf(t, rig.pool, rig.engine, podUpdateIssue) {
		t.Fatalf("the starts after the replacement's sweep = %+v, want one start row carrying the phase's resume task: the background work the dead process reported died with its pod",
			got)
	}
	notices := rig.silenceNotices()
	if len(notices) != 1 || notices[0].Kind != "worker-silent" {
		t.Fatalf("the notices of %s = %+v, want the one worker-silent notice its architect is owed", podUpdateIssue, notices)
	}
	rig.drain()
	assertPromptedWithItsPhasesTask(t, rig, conn, before)
}

// The worker's session reports between the sweep's read of the claims and the fact's
// transaction: its two-minute phase reminder re-armed, so its report says a reminder is due later
// than now. The handler refuses the claim for that report, which explains the quiet for now; but
// that refusal must not spend the fact's id. The reminder can come due and start no turn, and
// then neither the last step nor the launch the id is keyed on has moved (workerSilentEventID):
// a spent id would be skipped at every later sweep, and the worker never repaired nor its
// architect told. The refusal leaves the fact unspent (intake.Result.Unspent), so the sweep after
// the reminder came due applies the same id and repairs the worker.
func TestSilentPhaseWorkerWhoseReminderReArmedAfterTheSweepReadGetsItsTaskOnceItComesDue(t *testing.T) {
	t.Parallel()
	rig := aSilentPhaseWorker(t)
	worker := claim.RoleImplementer
	rig.goesQuiet(worker)
	conn := rig.workers[worker]
	before := len(conn.Prompts())
	claims, err := rig.sup.EveryClaimOfProject(rig.ctx)
	if err != nil {
		t.Fatalf("read the claims for the sweep: %v", err)
	}
	due := rig.clock.Now().UTC().Add(2 * time.Minute)
	known, err := rig.st.PutClaimActivity(rig.ctx, rig.tokens[worker], rig.claimOf(worker).Generation,
		claim.SessionActivity{At: rig.clock.Now().UTC(), Phase: claim.PhaseActivity{NextReminderAt: &due}})
	if err != nil || !known {
		t.Fatalf("report the re-armed reminder of the %s: known %v, %v", worker, known, err)
	}

	rig.s.tellSilentPhaseWorkers(rig.ctx, claims)

	if got := rig.starts(); len(got) != 0 {
		t.Fatalf("the supervise rows of %s = %+v, want none: the worker's own reminder is due later than now", podUpdateIssue, got)
	}
	if notices := rig.silenceNotices(); len(notices) != 0 {
		t.Fatalf("the notices of %s = %+v, want none: the worker's own reminder is due later than now", podUpdateIssue, notices)
	}

	rig.clock.advance(3 * time.Minute)

	rig.sweepForSilence()

	if got := rig.starts(); len(got) != 1 || got[0].Op != "start" || got[0].Task != resumeTaskOf(t, rig.pool, rig.engine, podUpdateIssue) {
		t.Fatalf("the supervise rows of %s = %+v, want one start row carrying the phase's resume task: the refusal for the reminder spent the silence's id",
			podUpdateIssue, got)
	}
	notices := rig.silenceNotices()
	if len(notices) != 1 || notices[0].Kind != "worker-silent" {
		t.Fatalf("the notices of %s = %+v, want the one worker-silent notice its architect is owed", podUpdateIssue, notices)
	}
	rig.drain()
	assertPromptedWithItsPhasesTask(t, rig, conn, before)
}

// A dead process's report of background work can reach the store after the relaunch that
// replaced it: the route authenticated it just before the launch and writes it just after the
// launch's clear. Written, it would stand on the new launch as the replacement's own report, and
// a Claude Code replacement, which reports only at its Stop hook, and whose one turn here is the
// relaunch's own sentence, would never be repaired, its architect told instead, at the background
// bound, of a job the pod replacement killed. The store writes a report only onto the launch it
// belongs to (store's PutClaimActivity), so the sweep reads the replacement as a session that has
// reported nothing and sends it its phase's task at the silence bound.
func TestSilentPhaseWorkerWhoseDeadProcessReportLandedAfterItsRelaunchGetsItsTaskAgain(t *testing.T) {
	t.Parallel()
	rig := aBackgroundStalledWorker(t)
	worker := claim.RoleImplementer
	token := rig.tokens[worker]
	rig.handle(worker, supervise.StreamTurnStart{Claim: token})
	rig.handle(worker, supervise.StreamTurnEnd{Claim: token})
	rig.awaitClaim(worker, "its turn to end", func(c supervise.Claim) bool { return c.State != supervise.StateWorking })
	old := rig.claimOf(worker).Generation
	rig.displacedInto(worker, podUpdateReplacementPod)
	rig.takesRelaunchSentence(worker, "The daemon has no report of the background work of your last turn.")
	if _, err := rig.st.PutClaimActivity(rig.ctx, token, old, claim.SessionActivity{
		At:             rig.clock.Now().UTC(),
		BackgroundWork: claim.BackgroundWork{Running: true, Kinds: []string{"claude-background-task"}},
	}); err != nil {
		t.Fatalf("write the dead process's report: %v", err)
	}
	conn := rig.workers[worker]
	before := len(conn.Prompts())
	rig.clock.advance(podUpdateSilence + time.Minute)

	rig.sweepForSilence()

	if got := rig.starts(); len(got) != 1 || got[0].Op != "start" || got[0].Task != resumeTaskOf(t, rig.pool, rig.engine, podUpdateIssue) {
		t.Fatalf("the supervise rows of %s = %+v, want one start row carrying the phase's resume task: the report is the dead launch's, not the replacement's",
			podUpdateIssue, got)
	}
	notices := rig.silenceNotices()
	if len(notices) != 1 || notices[0].Kind != "worker-silent" {
		t.Fatalf("the notices of %s = %+v, want the one worker-silent notice its architect is owed", podUpdateIssue, notices)
	}
	rig.drain()
	assertPromptedWithItsPhasesTask(t, rig, conn, before)

	rig.clock.advance(podUpdateBackground)

	rig.sweepForSilence()

	for _, notice := range rig.silenceNotices() {
		if notice.Kind == "worker-background-stalled" {
			t.Fatalf("the sweep past the background bound wrote %+v: the background work it names is the dead launch's", notice)
		}
	}
}

const silenceBlocker = "LEGION-485"

func (r *podUpdateRig) waitsOn(blocker string) {
	r.t.Helper()
	recordWaitingOn(r.ctx, r.t, r.pool, "LEGION", podUpdateIssue, blocker, r.clock.Now())
}

func recordWaitingOn(ctx context.Context, t *testing.T, pool *store.Pool, project, issue, blocker string, at time.Time) {
	t.Helper()
	records := record.NewStore()
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		var seq int64
		if err := tx.QueryRow(ctx, `select coalesce(max(dispatch_seq), 0) from dispatch_issues where key = $1`,
			issue).Scan(&seq); err != nil {
			return err
		}
		for _, reading := range []record.DispatchReading{
			{Key: issue, Project: project, Seq: seq + 1, Status: record.Carry("in_progress"), Parent: record.Carry(""),
				Blockers: record.Carry([]string{blocker})},
			{Key: blocker, Project: project, Seq: 1, Status: record.Carry("in_progress"), Parent: record.Carry(""),
				Blockers: record.Carry[[]string](nil)},
		} {
			if err := records.PutDispatchIssue(ctx, tx, reading); err != nil {
				return err
			}
		}
		return records.ReleaseSlotForWait(ctx, tx, issue, at)
	}); err != nil {
		t.Fatalf("record %s as waiting on %s: %v", issue, blocker, err)
	}
}

func (r *podUpdateRig) waitEnds(blocker string) {
	r.t.Helper()
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := r.records.PutDispatchIssue(r.ctx, tx, record.DispatchReading{Key: blocker, Project: "LEGION", Seq: 2,
			Status: record.Carry("done")}); err != nil {
			return err
		}
		if err := r.records.PutSlot(r.ctx, tx, record.Slot{Issue: podUpdateIssue, Index: 0, AdmittedAt: r.clock.Now()}); err != nil {
			return err
		}
		return r.records.ClearReleasedForWait(r.ctx, tx, podUpdateIssue)
	}); err != nil {
		r.t.Fatalf("end the wait of %s on %s: %v", podUpdateIssue, blocker, err)
	}
}

// R9 of dispatch://INFRA-2746, on the booted supervision. The issue's implementer goes quiet
// while the daemon records the issue as waiting on another issue (record.Issue.ReleasedForWaitAt):
// the sweeps under a day write no start row and no notice, though the worker is past
// `worker_silence_minutes`, since the start would wait for the slot the issue gave back and hold
// its pod meanwhile. The first sweep past workflow.WaitSilenceBound tells the architect once, with a
// notice naming that bound, and still writes no start row; the sweep after it writes nothing
// more. Once the blocker is done and the issue takes its slot back, which clears the mark, the
// next sweep writes the start row, and the worker is prompted with its phase's task.
//
// INFRA-2753 is the case: its daemon wrote the start row and published the notice while the
// issue waited on LINUX-1478, holding no slot.
func TestSilentPhaseWorkerOfAnIssueWaitingOnAnotherGetsItsTaskOnceTheWaitEnds(t *testing.T) {
	t.Parallel()
	rig := aSilentPhaseWorker(t)
	worker := claim.RoleImplementer
	rig.waitsOn(silenceBlocker)
	last := rig.clock.Now().UTC()
	rig.goesQuiet(worker)
	conn := rig.workers[worker]
	before := len(conn.Prompts())

	rig.sweepForSilence()
	rig.clock.advance(workflow.WaitSilenceBound - (podUpdateSilence + time.Minute) - time.Minute)
	rig.sweepForSilence()

	if got := rig.starts(); len(got) != 0 {
		t.Fatalf("the supervise rows of %s under a day = %+v, want none: the issue waits on %s and holds no slot for the start", podUpdateIssue, got, silenceBlocker)
	}
	if notices := rig.silenceNotices(); len(notices) != 0 {
		t.Fatalf("the notices of %s under a day = %+v, want none: the bound of a worker of a waiting issue is %s", podUpdateIssue, notices, workflow.WaitSilenceBound)
	}

	rig.clock.advance(2 * time.Minute)
	rig.sweepForSilence()
	rig.clock.advance(time.Minute)
	rig.sweepForSilence()

	if got := rig.starts(); len(got) != 0 {
		t.Fatalf("the supervise rows of %s past a day = %+v, want none: the issue still waits", podUpdateIssue, got)
	}
	notices := rig.silenceNotices()
	if len(notices) != 1 || notices[0].Kind != "worker-silent" || notices[0].Role != worker {
		t.Fatalf("the notices of %s past a day = %+v, want the one worker-silent notice of the implementer", podUpdateIssue, notices)
	}
	for _, part := range []string{last.Format(time.RFC3339), "WaitSilenceBound", "24 hours", "wrote no start row"} {
		if !strings.Contains(notices[0].Reason, part) {
			t.Errorf("the notice's reason %q names no %q, which its architect needs to read the silence", notices[0].Reason, part)
		}
	}

	rig.waitEnds(silenceBlocker)
	rig.sweepForSilence()

	want := record.SuperviseRequest{Op: "start", Tree: podUpdateIssue, Role: worker, Generation: 1, Phase: phase.Implementing,
		PlanTask: planwords.DefaultTask, Agent: (planwords.Agent{Task: planwords.DefaultTask, Place: 2}).ID(),
		Task: resumeTaskOf(t, rig.pool, rig.engine, podUpdateIssue), Entry: silenceEntry, ResumeTask: true, ResendEntry: true, NeedsSlot: true}
	if got := rig.starts(); len(got) != 1 || got[0] != want {
		t.Fatalf("the supervise rows of %s once the wait ended = %+v, want %+v: the first sweep after the slot sends the task", podUpdateIssue, got, want)
	}
	if notices := rig.silenceNotices(); len(notices) != 2 || !strings.Contains(notices[1].Reason, "worker_silence_minutes") {
		t.Fatalf("the notices of %s once the wait ended = %+v, want the wait's notice and the repair's, which names worker_silence_minutes", podUpdateIssue, notices)
	}
	rig.drain()
	assertPromptedWithItsPhasesTask(t, rig, conn, before)
}
