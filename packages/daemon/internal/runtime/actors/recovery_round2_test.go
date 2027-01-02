package actors

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/actorrequests"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/quiet/quiettest"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/actors/substrate"
	"github.com/sjawhar/legion/daemon/internal/shimwire"

	"google.golang.org/grpc/codes"
)

// noReads says that the owner read no actor state over the scenario, and then shows that one read
// on the runtime's connection counts: an all-clear from a counter that cannot move says nothing.
func noReads(t *testing.T, g *rig, owner Owner, what string) {
	t.Helper()
	if reads := g.reads.Load(); reads != 0 {
		t.Fatalf("%s read actor state %d times, want none", what, reads)
	}
	if _, err := substrate.NewReader(g.runtimeConn).GetActor(g.ctx, refOf(owner)); err != nil {
		t.Fatal(err)
	}
	if reads := g.reads.Load(); reads != 1 {
		t.Fatalf("control: one GetActor on the runtime's connection counted %d reads, want one", reads)
	}
}

// newQuietRecoveryRig is newQuietRig over an owner store that records recoveries, as the daemon's
// store does, and returns the store and the locator of the tester's first generation.
func newQuietRecoveryRig(t *testing.T) (*quietRig, *recoveryOwners, runtime.Locator) {
	t.Helper()
	q := &quietRig{launchers: &quiettest.Launchers{}, timers: &quiettest.ManualTimers{}}
	var owners *recoveryOwners
	q.rig = newRig(t, func(o *Options) {
		base := o.Owners.(*fakeOwners)
		q.sleeps = &sleepOwners{fakeOwners: base}
		owners = &recoveryOwners{fakeOwners: base, recs: map[string]Recovery{}}
		o.Owners = owners
		o.StopProof = &stopProofSpy{}
		o.OwnJobWaits = func(string) bool { return q.ownJob.Load() }
	})
	q.mu.Lock()
	q.admit = q.launchers
	q.mu.Unlock()
	spec := q.spec(testIssue, claim.RoleTester, 1)
	loc, err := q.r.Spawn(q.ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	q.actor = q.owner(testIssue)
	q.tester = q.agentOf(spec.Claim, q.actor)
	q.d = q.decider()
	return q, owners, loc
}

// A quiet suspend records the open that the tester owes. A release then moves the suspended actor
// to a template its snapshot does not restore on, so its next resume boots afresh and runs no agent
// of its earlier boot: the write that records the new boot drops the open, and the actor runs with
// nothing owed. The earlier generation is gone, and the supervisor's resume starts the tester again
// from its saved session. The control is the quiet resume of
// TestAQuietActorSuspendsAndResumesWithTheSameProcesses, where the thaw keeps the processes and the
// open is sent; an owner that keeps the open after a fresh boot waits for a launcher that never
// connects, and the test fails at the wake. A quiet period whose suspend the agent's admission calls
// off runs again.
func TestAQuietActorThatBootsAfreshAfterARelease(t *testing.T) {
	t.Parallel()
	q, owners, loc := newQuietRecoveryRig(t)
	uid := q.actor.UID
	boot := owners.recoveryOf(uid).Worker.Boot
	untilTrue(t, "a quiet suspend that records the open that "+string(q.tester.Token)+" owes", func() bool {
		q.quietPeriod()
		sleep := q.sleeps.sleepOf(uid)
		return sleep.Suspended && sleep.Transition == "" && slices.Equal(sleep.Opens, []string{string(q.tester.Token)})
	})
	if !owners.recoveryOf(uid).Saved {
		t.Fatal("the quiet suspend recorded no confirmed save")
	}
	q.r.actors.IssueTemplate, q.r.actors.IssueColdTemplate = releasedTemplate, releasedColdTemplate
	if err := q.r.MoveReleased(q.ctx); err != nil {
		t.Fatal(err)
	}
	if rec := owners.recoveryOf(uid); rec.Template != releasedTemplate {
		t.Fatalf("after the move the record names the template %q, not %q", rec.Template, releasedTemplate)
	}
	q.wake()
	untilTrue(t, "the actor running with no open owed", func() bool { return runsFree(q.sleeps.sleepOf(uid)) })
	q.d.Wait()
	rec := owners.recoveryOf(uid)
	if rec.Worker.Boot == boot || rec.Worker.Boot != rec.Worker.Activation {
		t.Fatalf("after the wake the worker is %+v, want a boot of its own activation, not %s", rec.Worker, boot)
	}
	if restart := lastRestart(t, rec); restart.Cause != CauseRelease || !restart.Cold {
		t.Fatalf("the restart record is %+v, want a cold restart caused by %q", restart, CauseRelease)
	}
	untilBootedOn(t, q.rig, releasedTemplate)
	if obs, err := q.r.Probe(q.ctx, loc); err != nil || obs.Kind != runtime.Gone {
		t.Fatalf("the probe of the earlier generation after the fresh boot = %+v, %v, want gone", obs, err)
	}
	resumed := q.spec(testIssue, claim.RoleTester, 2)
	resumed.ResumeSession = "5f0c5a34-2b56-4d0e-9a53-6a1f0c1f7a10"
	if _, err := q.r.Resume(q.ctx, &loc, resumed); err != nil {
		t.Fatal(err)
	}
	if start, ok := q.launcherStart(resumed.Claim, 2); !ok || !slices.Contains(start.Argv, "--resume="+resumed.ResumeSession) {
		t.Fatalf("the resume of the tester started %+v (sent %t), want it to resume %s", start.Argv, ok, resumed.ResumeSession)
	}
	noReads(t, q.rig, q.actor, "the quiet suspend, the move and the fresh boot")
}

// A move of a suspended actor whose UpdateActor committed and lost its reply is recorded as an
// outcome not known: the owner raises no refusal, starts no other move, and settles the move from
// the next lifecycle answer, which names the actor's template. The actor then starts on the released
// template with its release restart recorded. The control is the refused move in
// TestARefusedMoveLeavesTheActorSuspendedAndRevertsNothing, which clears the target; an owner that
// reads the ABORTED answer to the second send as a refusal leaves no target, and the test fails
// there.
func TestAMoveWhoseUpdateLostItsReplyIsSettledByTheNextAnswer(t *testing.T) {
	t.Parallel()
	g, owners, _ := newRecoveryRig(t)
	actor := spawnTester(t, g, owners)
	suspendAsleep(t, g, owners, actor, true)
	g.r.actors.IssueTemplate, g.r.actors.IssueColdTemplate = releasedTemplate, releasedColdTemplate
	g.ate.LoseReplyAfterCommit("UpdateActor")
	from := len(g.callLog())
	if err := g.r.MoveReleased(g.ctx); err != nil {
		t.Fatal(err)
	}
	unknownMove(t, g, owners, actor, from)
	if err := g.r.MoveReleased(g.ctx); err != nil {
		t.Fatal(err)
	}
	if moves := countCalls(lifecycleCalls(g, from), "UpdateActor "+releasedTemplate); moves != 2 {
		t.Fatalf("the moves called %q, want the first update and its one resend: no move while the outcome is unknown", lifecycleCalls(g, from))
	}
	settledByTheWake(t, g, owners, actor)
	noReads(t, g, actor, "the move whose reply was lost and the wake after it")
}

// A daemon cut after a move's UpdateActor committed, before its answer came, sends the update again
// at its next start, as the record's moving phase holds it. The update's version is stale by then,
// so Agent Substrate answers ABORTED, and the owner records the outcome as not known; the next
// lifecycle answer settles it. The control is the same as in
// TestAMoveWhoseUpdateLostItsReplyIsSettledByTheNextAnswer.
func TestAMoveCutAfterItsUpdateCommittedIsSettledAfterTheRestart(t *testing.T) {
	t.Parallel()
	g, owners, _ := newRecoveryRig(t)
	actor := spawnTester(t, g, owners)
	suspendAsleep(t, g, owners, actor, true)
	g.r.actors.IssueTemplate, g.r.actors.IssueColdTemplate = releasedTemplate, releasedColdTemplate
	g.ate.LoseReplyAfterCommit("UpdateActor")
	from := len(g.callLog())
	ctx, cut := context.WithCancel(g.ctx)
	moved := make(chan error, 1)
	go func() { moved <- g.r.MoveReleased(ctx) }()
	untilTrue(t, "the committed update", func() bool {
		state, held := g.actorState(actor)
		return held && state.Template == releasedTemplate && countCalls(g.callLog()[from:], "UpdateActor "+releasedTemplate) == 1
	})
	cut()
	select {
	case err := <-moved:
		if err == nil {
			t.Fatal("the move cut before its answer came returned no error")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the move did not end at its cut")
	}
	if sleep, rec := owners.sleepOf(actor.UID), owners.recoveryOf(actor.UID); sleep.Phase != PhaseMoving || rec.Target != releasedTemplate {
		t.Fatalf("after the cut the record holds %+v with the target %q, want the move recorded with its target %s", sleep, rec.Target, releasedTemplate)
	}
	g.restart()
	if err := g.r.ReplayTransitions(g.ctx, 30*time.Second); err != nil {
		t.Fatal(err)
	}
	unknownMove(t, g, owners, actor, from)
	settledByTheWake(t, g, owners, actor)
	noReads(t, g, actor, "the cut move, the restart and the wake")
}

func unknownMove(t *testing.T, g *rig, owners *recoveryOwners, actor Owner, from int) {
	t.Helper()
	untilTrue(t, "the move recorded with its outcome unknown", func() bool {
		sleep, rec := owners.sleepOf(actor.UID), owners.recoveryOf(actor.UID)
		return sleep.Suspended && sleep.Transition == "" && rec.Target == releasedTemplate
	})
	if alerts := alertsOf(g, "actor-move-refused"); len(alerts) != 0 {
		t.Fatalf("the move whose outcome is not known raised %q", alerts)
	}
	if calls := lifecycleCalls(g, from); slices.Contains(calls, "RevertActor") {
		t.Fatalf("the move whose outcome is not known reverted the actor: %q", calls)
	}
}

func settledByTheWake(t *testing.T, g *rig, owners *recoveryOwners, actor Owner) {
	t.Helper()
	if err := wake(g, actor); err != nil {
		t.Fatal(err)
	}
	rec := owners.recoveryOf(actor.UID)
	if rec.Target != "" || rec.Template != releasedTemplate || rec.Worker.Template != releasedTemplate {
		t.Fatalf("after the wake the record is %+v, want the move settled on %s", rec, releasedTemplate)
	}
	if restart := lastRestart(t, rec); restart.Cause != CauseRelease || !restart.Cold || rec.Owed != "" {
		t.Fatalf("after the wake the record holds the restart %+v and owes %q, want a cold release restart and none owed", restart, rec.Owed)
	}
	untilBootedOn(t, g, releasedTemplate)
}

// The cold start after a drain whose SuspendActor committed and lost its reply chooses its template
// from the snapshot that the revert's answer names, not from the record. The actor runs on its twin
// template after an earlier cold start, and the lost suspend took a memory snapshot on the twin, so a
// resume on the twin would restore it; the revert's answer names that snapshot's template UID, and
// the owner moves the actor to its current template, where the snapshot restores volumes alone. The
// control is a cold target from the record alone, which keeps the twin, and the test fails at the
// lifecycle calls.
func TestAColdStartAfterALostDrainSuspendTakesItsTemplateFromTheRevert(t *testing.T) {
	t.Parallel()
	g, owners, proof := newRecoveryRig(t)
	actor := spawnTester(t, g, owners)
	if _, err := g.r.Serve(g.ctx, actorrequests.OpSuspend, actor.Atespace, actor.UID, nil); err != nil {
		t.Fatal(err)
	}
	if uids := owners.recoveryOf(actor.UID).TemplateUIDs; uids[issueTemplate] == "" {
		t.Fatalf("the suspend's answer left the template UIDs %v, want the UID of %s", uids, issueTemplate)
	}
	g.mu.Lock()
	g.launched[actor.UID] = false
	g.mu.Unlock()
	if err := wake(g, actor); err != nil {
		t.Fatal(err)
	}
	proof.confirm(StopCompute)
	crashAt(t, g, actor)
	g.mu.Lock()
	g.launched[actor.UID] = false
	g.mu.Unlock()
	from := len(g.callLog())
	if err := g.r.ActorCrashed(g.ctx, actor.UID, "the activation crashed", time.Now()); err != nil {
		t.Fatal(err)
	}
	untilRecovered(t, g, owners, actor, from)
	proof.confirm("")
	proof.mu.Lock()
	proof.drainEnds = time.Now().Add(700 * time.Millisecond)
	proof.mu.Unlock()
	g.ate.LoseReplyAfterCommit("SuspendActor")
	activation := owners.recoveryOf(actor.UID).Worker.Activation
	g.mu.Lock()
	pid1 := g.pid1[actor.UID]
	g.mu.Unlock()
	if err := pid1.WriteFrame(shimwire.LauncherDrain{ID: "drain-1", Reason: shimwire.LauncherDrainSIGTERM, ActivationUID: activation}); err != nil {
		t.Fatal(err)
	}
	untilTrue(t, "the recovery after the drain's end", func() bool {
		sleep := owners.sleepOf(actor.UID)
		return sleep.Phase == PhaseConfirming && causeOf(sleep.Transition) == CauseDrain
	})
	if state, held := g.actorState(actor); !held || state.State != substrate.StateSuspended {
		t.Fatalf("Agent Substrate holds the actor %+v (held %t) after the lost suspend, want it suspended", state, held)
	}
	g.mu.Lock()
	g.launched[actor.UID] = false
	g.mu.Unlock()
	from = len(g.callLog())
	proof.confirm(StopCompute)
	want := []string{"RevertActor", "UpdateActor " + issueTemplate, "ResumeActor"}
	untilTrue(t, "the cold start", func() bool {
		return len(lifecycleCalls(g, from)) >= len(want) && owners.sleepOf(actor.UID).Transition == ""
	})
	if got := lifecycleCalls(g, from); !slices.Equal(got, want) {
		t.Fatalf("the cold start called %q, want %q", got, want)
	}
	if restart := lastRestart(t, owners.recoveryOf(actor.UID)); restart.Cause != CauseDrain || !restart.Cold {
		t.Fatalf("the restart record is %+v, want a cold restart caused by %q", restart, CauseDrain)
	}
	untilBootedOn(t, g, issueTemplate)
	noReads(t, g, actor, "the suspend, the recoveries and the drain")
}

// PID 1 that ended the processes of its activation exits only at the owner's receipt, which the
// owner sends once it has recorded the stop. A daemon cut after PID 1's answer and before that
// write sends no receipt, so PID 1 stays and answers again from what it kept when the next daemon
// asks, and the actor starts cold. The control sends the receipt before the write: PID 1 exits,
// the cut daemon's write is lost, and no PID 1 is left to prove the stop to the next daemon, so the
// test fails at the receipt.
func TestTheOwnerRecordsTheStopBeforeItsReceiptOfPIDOnesAnswer(t *testing.T) {
	t.Parallel()
	g, owners, _ := newRecoveryRig(t, func(o *Options) { o.RecoveryRetry = time.Minute })
	actor := spawnSaved(t, g, owners)
	worker := owners.recoveryOf(actor.UID).Worker
	g.mu.Lock()
	g.keepChildren = false
	g.mu.Unlock()
	owners.failNext(PhaseReverting)
	crashAt(t, g, actor)
	if err := g.r.ActorCrashed(g.ctx, actor.UID, "the activation crashed", time.Now()); err != nil {
		t.Fatal(err)
	}
	untilTrue(t, "the write of the stop that the cut loses", func() bool { return owners.failures() == 1 })
	receipts := func() []string {
		g.mu.Lock()
		defer g.mu.Unlock()
		return slices.Clone(g.endedTaken[actor.UID])
	}
	if got := receipts(); len(got) != 0 {
		t.Fatalf("the owner sent PID 1 the receipts %q before it recorded the stop", got)
	}
	g.options.RecoveryRetry = 50 * time.Millisecond
	g.restart()
	g.launch(substrate.Actor{Ref: refOf(actor), ActivationUID: worker.Activation})
	from := len(g.callLog())
	if err := g.r.SweepWorkers(g.ctx, func(Worker) (WorkerLoss, bool) { return WorkerLoss{}, false }); err != nil {
		t.Fatal(err)
	}
	untilRecovered(t, g, owners, actor, from)
	if got := receipts(); !slices.Contains(got, worker.Activation) {
		t.Fatalf("PID 1 got the receipts %q, want one of the recorded activation %s", got, worker.Activation)
	}
	if restart := lastRestart(t, owners.recoveryOf(actor.UID)); restart.Cause != CauseCrashed || !restart.Cold {
		t.Fatalf("the restart record is %+v, want a cold restart caused by %q", restart, CauseCrashed)
	}
	noReads(t, g, actor, "the cut recovery and the restart")
}

// A drain whose suspend succeeded owes the actor a warm resume, and the record holds that debt as
// its own phase: a daemon cut after the save and before the resume's record resumes the actor at its
// next start (ReplayTransitions), warm, with no revert and no cold start. The control records the
// save with no phase, as before: the actor is left asleep, and the test fails at the resume.
func TestADrainSaveCutBeforeItsResumeResumesAtTheNextStart(t *testing.T) {
	t.Parallel()
	g, owners, _ := newRecoveryRig(t)
	actor := spawnTester(t, g, owners)
	activation := owners.recoveryOf(actor.UID).Worker.Activation
	owners.failNext(SleepResuming)
	g.mu.Lock()
	pid1 := g.pid1[actor.UID]
	g.mu.Unlock()
	if err := pid1.WriteFrame(shimwire.LauncherDrain{ID: "drain-1", Reason: shimwire.LauncherDrainSIGTERM, ActivationUID: activation}); err != nil {
		t.Fatal(err)
	}
	untilTrue(t, "the write of the resume that the cut loses", func() bool { return owners.failures() == 1 })
	if rec := owners.recoveryOf(actor.UID); !rec.Saved {
		t.Fatalf("the drain's suspend recorded %+v, want a confirmed save", rec)
	}
	g.restart()
	from := len(g.callLog())
	if err := g.r.ReplayTransitions(g.ctx, 30*time.Second); err != nil {
		t.Fatal(err)
	}
	untilTrue(t, "the resume the record owed", func() bool {
		sleep := owners.sleepOf(actor.UID)
		return !sleep.Suspended && sleep.Transition == "" && slices.Contains(g.callLog()[from:], "ResumeActor")
	})
	calls := lifecycleCalls(g, from)
	if slices.Contains(calls, "RevertActor") || slices.ContainsFunc(calls, func(call string) bool { return strings.HasPrefix(call, "UpdateActor") }) {
		t.Fatalf("the replayed resume of a saved actor started it cold: %q", calls)
	}
	untilBoots(t, g, 1)
	noReads(t, g, actor, "the drain, its save and the replayed resume")
}

// A drain resume that Agent Substrate refuses leaves the record owing it, and the owner sends it
// again. The refusal does not show that the attempt placed no worker, so the save does not settle
// the attempt: the resume sent again starts the actor cold, on its twin template. The control is an
// owner that records the refused resume as a plain sleep: nothing sends the resume, and the test
// fails at the resume.
func TestARefusedDrainResumeIsSentAgain(t *testing.T) {
	t.Parallel()
	g, owners, _ := newRecoveryRig(t, func(o *Options) { o.ProvisionBound = 5 * time.Second })
	actor := spawnTester(t, g, owners)
	activation := owners.recoveryOf(actor.UID).Worker.Activation
	g.ate.FailNext("ResumeActor", codes.ResourceExhausted)
	g.mu.Lock()
	pid1 := g.pid1[actor.UID]
	g.mu.Unlock()
	from := len(g.callLog())
	if err := pid1.WriteFrame(shimwire.LauncherDrain{ID: "drain-1", Reason: shimwire.LauncherDrainSIGTERM, ActivationUID: activation}); err != nil {
		t.Fatal(err)
	}
	untilTrue(t, "the resume after the drain", func() bool {
		sleep := owners.sleepOf(actor.UID)
		return !sleep.Suspended && sleep.Transition == "" && countCalls(g.callLog()[from:], "ResumeActor") == 2
	})
	calls := lifecycleCalls(g, from)
	refused, again := slices.Index(calls, "ResumeActor"), slices.Index(calls, "RevertActor")
	if refused < 0 || again < refused {
		t.Fatalf("the owner's calls after the drain were %q, want the refused resume and then a cold start", calls)
	}
	untilBoots(t, g, 2)
	untilBootedOn(t, g, issueColdTemplate)
	noReads(t, g, actor, "the drain and its resumes")
}

// A daemon that starts with a failing run of agent starts already overdue for its alert restores
// that run and alerts at once, and a start that succeeds after it ends the run with no second alert.
// The control is the alert itself, which the restored run raises; an owner that stops a timer the
// overdue run never set panics at the successful start, and the test fails there.
func TestARestoredOverdueFailingRunTakesASuccessfulStartAfterIt(t *testing.T) {
	t.Parallel()
	start := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	clock := &testClock{at: start}
	g, owners, _ := newRecoveryRig(t, func(o *Options) { o.Now = clock.now })
	actor := spawnTester(t, g, owners)
	g.refuseStart.Store(true)
	if _, err := g.r.Spawn(g.ctx, g.spec(testIssue, claim.RoleTester, 2)); err == nil {
		t.Fatal("the start of generation 2 succeeded, and the launcher refused it")
	}
	g.r.stopFailedStarts()
	clock.set(start.Add(FailedStartsAlertAfter + time.Minute))
	if err := g.r.watchRecordedFailedStarts(g.ctx); err != nil {
		t.Fatal(err)
	}
	untilTrue(t, "the alert of the restored overdue failing run", func() bool { return len(alertsOf(g, "actor-agent-failed-starts")) == 1 })
	g.refuseStart.Store(false)
	if _, err := g.r.Spawn(g.ctx, g.spec(testIssue, claim.RoleTester, 3)); err != nil {
		t.Fatal(err)
	}
	var ran []uint64
	for _, restart := range owners.recoveryOf(actor.UID).Restarts {
		if restart.Cause == CauseAgentExited && !restart.Failed && !restart.Pending {
			ran = append(ran, restart.Generation)
		}
	}
	if !slices.Equal(ran, []uint64{3}) {
		t.Fatalf("the record holds the starts that ran %v, want generation 3 alone", ran)
	}
	if alerts := alertsOf(g, "actor-agent-failed-starts"); len(alerts) != 1 {
		t.Fatalf("the successful start raised another alert: %q", alerts)
	}
}

// A recovery that the close of PID 1's link started takes the cause of a crash that comes during
// it, so a later hello of that PID 1 does not end it, and the actor starts cold. The control is the
// hello in TestAHelloOfTheRecordedActivationEndsTheRecoveryOfAClosedLink, which ends a recovery of a
// closed link alone; an owner that keeps the link's cause lets the hello end this one too, and the
// test fails at the cause.
func TestACrashDuringALinkLossRecoveryTakesItsCause(t *testing.T) {
	t.Parallel()
	g, owners, proof := newRecoveryRig(t, func(o *Options) { o.LinkGrace = 100 * time.Millisecond })
	actor := spawnSaved(t, g, owners)
	recorded := owners.recoveryOf(actor.UID)
	g.r.links.Link(actor.UID, actor.UID).Close()
	untilTrue(t, "the recovery of the closed link", func() bool {
		sleep := owners.sleepOf(actor.UID)
		return sleep.Phase == PhaseConfirming && causeOf(sleep.Transition) == CauseLinkClosed
	})
	crashAt(t, g, actor)
	if err := g.r.ActorCrashed(g.ctx, actor.UID, "the activation crashed during the recovery", time.Now()); err != nil {
		t.Fatal(err)
	}
	untilTrue(t, "the crash's cause on the recovery", func() bool {
		return causeOf(owners.sleepOf(actor.UID).Transition) == CauseCrashed
	})
	helloAgain(g, actor, recorded.Worker.Activation)
	time.Sleep(300 * time.Millisecond)
	if sleep := owners.sleepOf(actor.UID); sleep.Phase != PhaseConfirming {
		t.Fatalf("the hello of the recorded activation ended the crash recovery: %+v", sleep)
	}
	g.mu.Lock()
	g.launched[actor.UID] = false
	g.mu.Unlock()
	from := len(g.callLog())
	proof.confirm(StopCompute)
	untilRecovered(t, g, owners, actor, from)
	if restart := lastRestart(t, owners.recoveryOf(actor.UID)); restart.Cause != CauseCrashed || !restart.Cold {
		t.Fatalf("the restart record is %+v, want a cold restart caused by %q", restart, CauseCrashed)
	}
}

// The loss of the worker of an actor that recovers after the close of PID 1's link gives that
// recovery the worker's cause too, so the hello of its PID 1 does not end it. The control is the
// same as in TestACrashDuringALinkLossRecoveryTakesItsCause.
func TestAWorkerLossDuringALinkLossRecoveryTakesItsCause(t *testing.T) {
	t.Parallel()
	g, owners, _ := newRecoveryRig(t, func(o *Options) { o.LinkGrace = 100 * time.Millisecond })
	actor := spawnSaved(t, g, owners)
	worker := owners.recoveryOf(actor.UID).Worker
	g.r.links.Link(actor.UID, actor.UID).Close()
	untilTrue(t, "the recovery of the closed link", func() bool {
		sleep := owners.sleepOf(actor.UID)
		return sleep.Phase == PhaseConfirming && causeOf(sleep.Transition) == CauseLinkClosed
	})
	if err := g.r.WorkerGone(g.ctx, WorkerLoss{PodUID: worker.PodUID}); err != nil {
		t.Fatal(err)
	}
	untilTrue(t, "the worker's cause on the recovery", func() bool {
		return causeOf(owners.sleepOf(actor.UID).Transition) == CauseWorkerGone
	})
	helloAgain(g, actor, worker.Activation)
	time.Sleep(300 * time.Millisecond)
	if sleep := owners.sleepOf(actor.UID); sleep.Phase != PhaseConfirming || causeOf(sleep.Transition) != CauseWorkerGone {
		t.Fatalf("the hello of the recorded activation ended the worker-loss recovery: %+v", sleep)
	}
}

func helloAgain(g *rig, actor Owner, activation string) {
	g.mu.Lock()
	g.launched[actor.UID] = false
	g.mu.Unlock()
	g.launch(substrate.Actor{Ref: refOf(actor), ActivationUID: activation})
}

// suspendedByTheOwner spawns the tester and suspends its actor through the owner, as a quiet
// suspend or an operator's does, so the record holds no activation; PID 1 and its link end with
// the suspend.
func suspendedByTheOwner(t *testing.T, g *rig, owners *recoveryOwners) Owner {
	t.Helper()
	actor := spawnTester(t, g, owners)
	if _, err := g.r.Serve(g.ctx, actorrequests.OpSuspend, actor.Atespace, actor.UID, nil); err != nil {
		t.Fatal(err)
	}
	if owner := g.owner(testIssue); owner.Activation != "" {
		t.Fatalf("the owner's record names the activation %q after the suspend, want none", owner.Activation)
	}
	g.mu.Lock()
	g.launched[actor.UID] = false
	g.mu.Unlock()
	return actor
}

func wakeBriefly(g *rig, actor Owner) error {
	ctx, cancel := context.WithTimeout(g.ctx, 4*time.Second)
	defer cancel()
	_, err := g.r.SettleIssue(ctx, actor.UID, true)
	return err
}

func refusedResume(t *testing.T, owners *recoveryOwners, actor Owner) {
	t.Helper()
	untilTrue(t, "the recovery of the refused resume", func() bool {
		sleep := owners.sleepOf(actor.UID)
		return sleep.Phase == PhaseConfirming && causeOf(sleep.Transition) == CauseFailedResume
	})
}

func noRevertFor(t *testing.T, g *rig, what string) {
	t.Helper()
	reverts := countCalls(g.callLog(), "RevertActor")
	time.Sleep(300 * time.Millisecond)
	if now := countCalls(g.callLog(), "RevertActor"); now != reverts {
		t.Fatalf("the owner reverted the actor %d times %s", now-reverts, what)
	}
}

func recoveredByAnotherActivation(t *testing.T, g *rig, owners *recoveryOwners, actor Owner) {
	t.Helper()
	g.refuseResume.Store(false)
	g.refuseResumeFrom.Store(0)
	g.mu.Lock()
	g.keepChildren, g.launched[actor.UID] = false, false
	g.mu.Unlock()
	from := len(g.callLog())
	g.launch(substrate.Actor{Ref: refOf(actor), ActivationUID: "the-activation-the-lost-resume-placed"})
	untilRecovered(t, g, owners, actor, from)
	g.mu.Lock()
	asked := slices.Clone(g.endChildren[actor.UID])
	g.mu.Unlock()
	if !slices.Contains(asked, "the-activation-the-lost-resume-placed") {
		t.Fatalf("the owner asked PID 1 to end the processes of %q, not of the activation on its link", asked)
	}
	if restart := lastRestart(t, owners.recoveryOf(actor.UID)); restart.Cause != CauseFailedResume || !restart.Cold {
		t.Fatalf("the restart record is %+v, want a cold restart caused by %q", restart, CauseFailedResume)
	}
}

// A resume from a suspend records, before its call, a worker of no activation that keeps the
// boot and names the activation before it. A refusal of the first send placed nothing, so the record
// takes back the worker and the save it held, and the recovery reverts the saved actor. A
// FAILED_PRECONDITION after a send that got no answer, or in a resume that a restarted daemon sends
// again, may follow an activation that the earlier send placed: no proof of the earlier worker
// counts, and only PID 1 of another activation confirms the stop. The control keeps the earlier
// worker in the resume's record: the stop proof of that worker reverts the actor while the placed
// activation may run, and the test fails at the held revert.
func TestARefusedResumeKeepsNoWorkerUnlessItsFirstSendWasRefused(t *testing.T) {
	t.Parallel()
	t.Run("a refusal of the first send", func(t *testing.T) {
		g, owners, proof := newRecoveryRig(t)
		proof.confirm(StopCompute)
		actor := suspendedByTheOwner(t, g, owners)
		before := owners.recoveryOf(actor.UID)
		g.refuseResume.Store(true)
		if err := wakeBriefly(g, actor); err == nil {
			t.Fatal("the wake succeeded, and Agent Substrate refused its resume")
		}
		untilTrue(t, "the revert of the saved actor", func() bool {
			sleep := owners.sleepOf(actor.UID)
			return sleep.Suspended && sleep.Transition == "" && countCalls(g.callLog(), "RevertActor") == 1
		})
		if rec := owners.recoveryOf(actor.UID); rec.Worker.Activation != before.Worker.Activation || !rec.Saved {
			t.Fatalf("after the refusal of the first send the record holds %+v, want the worker and the save it held, %+v", rec, before)
		}
	})
	t.Run("a refusal after a send with no answer", func(t *testing.T) {
		g, owners, proof := newRecoveryRig(t)
		proof.confirm(StopCompute)
		actor := suspendedByTheOwner(t, g, owners)
		g.ate.LoseReplyAfterCommit("ResumeActor")
		g.refuseResumeFrom.Store(g.resumes.Load() + 2)
		if err := wakeBriefly(g, actor); err == nil {
			t.Fatal("the wake succeeded, and its resume lost its reply and was then refused")
		}
		refusedResume(t, owners, actor)
		if worker := owners.recoveryOf(actor.UID).Worker; worker.Activation != "" {
			t.Fatalf("a refusal after a send with no answer left the worker %+v, want no activation", worker)
		}
		noRevertFor(t, g, "with no proof of the activation the lost resume may have placed")
		recoveredByAnotherActivation(t, g, owners, actor)
		noReads(t, g, actor, "the refused resume and its recovery")
	})
	t.Run("a daemon cut after a send with no answer", func(t *testing.T) {
		g, owners, proof := newRecoveryRig(t)
		proof.confirm(StopCompute)
		actor := suspendedByTheOwner(t, g, owners)
		g.ate.LoseReplyAfterCommit("ResumeActor")
		from := len(g.callLog())
		ctx, cut := context.WithCancel(g.ctx)
		woke := make(chan error, 1)
		go func() {
			_, err := g.r.SettleIssue(ctx, actor.UID, true)
			woke <- err
		}()
		untilTrue(t, "the committed resume", func() bool {
			state, held := g.actorState(actor)
			return held && state.State == substrate.StateRunning && countCalls(g.callLog()[from:], "ResumeActor") == 1
		})
		cut()
		select {
		case err := <-woke:
			if err == nil {
				t.Fatal("the wake cut before its resume's answer came returned no error")
			}
		case <-time.After(10 * time.Second):
			t.Fatal("the wake did not end at its cut")
		}
		if sleep := owners.sleepOf(actor.UID); sleep.Phase != SleepResuming {
			t.Fatalf("after the cut the record holds %+v, want the resume recorded", sleep)
		}
		g.restart()
		g.refuseResume.Store(true)
		replaying, cancel := context.WithTimeout(g.ctx, 4*time.Second)
		err := g.r.ReplayTransitions(replaying, 30*time.Second)
		cancel()
		if err == nil {
			t.Fatal("the replayed resume that Agent Substrate refused returned no error")
		}
		refusedResume(t, owners, actor)
		if worker := owners.recoveryOf(actor.UID).Worker; worker.Activation != "" {
			t.Fatalf("a replayed resume that was refused left the worker %+v, want no activation", worker)
		}
		noRevertFor(t, g, "with no proof of the activation the cut resume may have placed")
		recoveredByAnotherActivation(t, g, owners, actor)
		noReads(t, g, actor, "the cut resume, the restart and the recovery")
	})
}

// A locator that names no boot, as one written before boots were recorded, is of an earlier boot
// once the record names one: after a cold start the probe finds its role gone, so the supervisor
// starts it again. The control counts an empty boot as the current one, and the probe finds the
// role only not connected.
func TestALocatorWithNoBootIsGoneAfterAColdStart(t *testing.T) {
	t.Parallel()
	g, owners, proof := newRecoveryRig(t)
	loc, err := g.r.Spawn(g.ctx, g.spec(testIssue, claim.RoleTester, 1))
	if err != nil {
		t.Fatal(err)
	}
	actor := g.owner(testIssue)
	untilBoots(t, g, 1)
	unbooted := *loc.Actor
	unbooted.Boot = ""
	loc.Actor = &unbooted
	proof.confirm(StopCompute)
	crashAt(t, g, actor)
	g.mu.Lock()
	g.launched[actor.UID] = false
	g.mu.Unlock()
	if err := g.r.ActorCrashed(g.ctx, actor.UID, "the activation crashed", time.Now()); err != nil {
		t.Fatal(err)
	}
	untilTrue(t, "the cold start", func() bool {
		return owners.sleepOf(actor.UID).Transition == "" && countCalls(g.callLog(), "RevertActor") == 1
	})
	if obs, err := g.r.Probe(g.ctx, loc); err != nil || obs.Kind != runtime.Gone {
		t.Fatalf("the probe of a locator with no boot after the cold start = %+v, %v, want gone", obs, err)
	}
}

// The owner counts a drain with no deadline from the worker pod from the SIGTERM that PID 1's notice
// names, or from the notice's receipt when that is earlier or the notice names no time, less the
// margin of one API call; a deadline from the worker pod ends it when that comes before the whole
// budget from the same time, and the budget ends it otherwise. The control is the notice that names
// no time, which counts from the receipt.
func TestADrainEndsByTheSIGTERMThatItsNoticeNames(t *testing.T) {
	t.Parallel()
	g, _, proof := newRecoveryRig(t)
	noticed := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	signaled := noticed.Add(-5 * time.Minute)
	for _, tc := range []struct {
		name     string
		signaled time.Time
		pod      time.Time
		want     time.Time
	}{
		{"a notice that names no time", time.Time{}, time.Time{}, noticed.Add(DrainBudget - DrainMargin)},
		{"a SIGTERM before the notice", signaled, time.Time{}, signaled.Add(DrainBudget - DrainMargin)},
		{"a SIGTERM after the notice", noticed.Add(time.Minute), time.Time{}, noticed.Add(DrainBudget - DrainMargin)},
		{"a pod deadline before the budget", signaled, signaled.Add(25 * time.Minute), signaled.Add(25 * time.Minute)},
		{"a pod deadline after the budget", signaled, signaled.Add(40 * time.Minute), signaled.Add(DrainBudget)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			proof.mu.Lock()
			proof.drainEnds = tc.pod
			proof.mu.Unlock()
			if got := g.r.drainEnds(g.ctx, Owner{Name: "the-actor"}, Worker{}, noticed, tc.signaled); !got.Equal(tc.want) {
				t.Fatalf("drainEnds = %s, want %s", got.Format(time.RFC3339), tc.want.Format(time.RFC3339))
			}
		})
	}
}

// The owner writes an agent's start into the record as pending before the launcher's start frame
// goes out, so a daemon cut after the frame keeps it, and a start that never went out removes it. A
// pending start neither fails nor runs, so it neither starts nor ends a failing run. The control is
// the failed start, which starts a failing run that the pending start after it leaves failing.
func TestAnAgentStartIsPendingUntilItsOutcome(t *testing.T) {
	t.Parallel()
	g, owners, _ := newRecoveryRig(t)
	actor := spawnTester(t, g, owners)
	role := string(claim.RoleTester)
	entries := func(request string) []Restart {
		var out []Restart
		for _, restart := range owners.recoveryOf(actor.UID).Restarts {
			if restart.Request == request {
				out = append(out, restart)
			}
		}
		return out
	}
	g.r.recordAgentStart(g.ctx, actor, role, 5, "request-5", startPending)
	if got := entries("request-5"); len(got) != 1 || !got[0].Pending {
		t.Fatalf("the start written before its frame is recorded as %+v, want one pending entry", got)
	}
	g.r.recordAgentStart(g.ctx, actor, role, 5, "request-5", startNotSent)
	if got := entries("request-5"); len(got) != 0 {
		t.Fatalf("a start that never went out is recorded as %+v, want no entry", got)
	}
	g.r.recordAgentStart(g.ctx, actor, role, 6, "request-6", startFailed)
	g.r.recordAgentStart(g.ctx, actor, role, 7, "request-7", startPending)
	g.restart()
	if got := entries("request-7"); len(got) != 1 || !got[0].Pending {
		t.Fatalf("after the restart the pending start is recorded as %+v, want it kept", got)
	}
	if _, generation, failing := failingRun(owners.recoveryOf(actor.UID).Restarts, role); !failing || generation != 6 {
		t.Fatalf("failingRun = generation %d, failing %t; want the failed generation 6 failing, with the pending start after it counted as neither", generation, failing)
	}
}

// The boot's replay of recorded transitions does not let one actor whose lock is held hold up the
// others: each replay runs on its own, and ReplayTransitions returns at its bound with the held one
// named as not finished, which finishes once its lock is free. The control replays the actors one
// after another: the held actor holds up the other, and the test fails at its resume.
func TestAReplayHeldOnOneActorHoldsUpNoOther(t *testing.T) {
	t.Parallel()
	g, owners, _ := newRecoveryRig(t)
	first := spawnTester(t, g, owners)
	if _, err := g.r.Spawn(g.ctx, g.spec(otherIssue, claim.RoleTester, 1)); err != nil {
		t.Fatal(err)
	}
	second := g.owner(otherIssue)
	for _, actor := range []Owner{first, second} {
		suspendAsleep(t, g, owners, actor, true)
		owners.put(actor.UID, Sleep{Transition: transitionID("resume"), Phase: SleepResuming}, func(*Recovery) {})
	}
	unlock := g.r.lock(first.Key)
	held := true
	t.Cleanup(func() {
		if held {
			unlock()
		}
	})
	replayed := make(chan error, 1)
	go func() { replayed <- g.r.ReplayTransitions(g.ctx, time.Second) }()
	untilTrue(t, "the resume of the actor whose lock is free", func() bool {
		sleep := owners.sleepOf(second.UID)
		return !sleep.Suspended && sleep.Transition == ""
	})
	select {
	case err := <-replayed:
		if err == nil || !strings.Contains(err.Error(), "did not end within") {
			t.Fatalf("ReplayTransitions with one actor held = %v, want the bound's error", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("ReplayTransitions did not return at its bound while one actor was held")
	}
	if sleep := owners.sleepOf(first.UID); sleep.Phase != SleepResuming {
		t.Fatalf("the held actor's record holds %+v, want its resume still recorded", sleep)
	}
	held = false
	unlock()
	untilTrue(t, "the resume of the actor once its lock is free", func() bool {
		sleep := owners.sleepOf(first.UID)
		return !sleep.Suspended && sleep.Transition == ""
	})
}

// A boot replay whose ctx ends before a transition does returns an error: the transition is left,
// and the caller is not told that every transition ended. The control is a replay that returns what
// it gathered when its ctx ends: the held transition has given no error yet, and the test fails.
func TestAReplayCutBeforeATransitionEndsSaysSo(t *testing.T) {
	t.Parallel()
	g, owners, _ := newRecoveryRig(t)
	actor := spawnTester(t, g, owners)
	suspendAsleep(t, g, owners, actor, true)
	owners.put(actor.UID, Sleep{Transition: transitionID("resume"), Phase: SleepResuming}, func(*Recovery) {})
	unlock := g.r.lock(actor.Key)
	defer unlock()
	ctx, cancel := context.WithTimeout(g.ctx, 200*time.Millisecond)
	defer cancel()
	if err := g.r.ReplayTransitions(ctx, time.Minute); err == nil || !strings.Contains(err.Error(), "was cut before they ended") {
		t.Fatalf("ReplayTransitions cut while one actor was held = %v, want the cut's error", err)
	}
	if sleep := owners.sleepOf(actor.UID); sleep.Phase != SleepResuming {
		t.Fatalf("the held actor's record holds %+v, want its resume still recorded", sleep)
	}
}
