package daemon

// The minute sweep tells a held refresh from the hold each machine publishes
// (supervise.ClaimView.RefreshHold), beside the stale-plugin pass and not inside it
// (tellHeldRefreshes): a claim the pass posts nothing to — an idle role whose task waits, a hold of
// a failed read whose store row reads settled while the refresh gate is full — is told all the
// same, and a claim the stale-plugin lane would not take is told nothing. These cases run real
// machines over the pod update rig's store and clock, and its supervision's sweep.

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// newHeldSweepRig is a pod update rig whose machines' feeds note every StalePlugin event they take
// (stalePosts) and whose supervision tells held refreshes (tellsHeldRefreshes).
func newHeldSweepRig(t *testing.T, roles ...podUpdateRole) (*podUpdateRig, *stalePosts) {
	t.Helper()
	posts := &stalePosts{triggers: map[claim.Token][]string{}}
	rig := newPodUpdateRigWith(t, podUpdateRigOptions{beforeDecision: posts.note}, roles...)
	tellsHeldRefreshes(rig)
	return rig, posts
}

// tellsHeldRefreshes gives rig's supervision the teller's answers of a workflow over the rig's own
// store and engine, and the limit tellerLimit, as the daemon wires them (plan.enqueueOnceWith,
// plan.leaveKeeps, config.Config.WorkerBackground).
func tellsHeldRefreshes(rig *podUpdateRig) {
	w := &workflowRuntime{pool: rig.pool, records: rig.records, dispatchProject: "LEGION", log: rig.log, engine: rig.engine}
	rig.s.cfg.WorkerBackground = tellerLimit
	rig.s.plan.enqueueOnceWith, rig.s.plan.leaveKeeps = w.enqueueOutboxOnceWith, rig.engine.LeaveKeeps
}

// staleIdle is role's claim of the rig's issue, registered in its pod, idle, on a plugin contract
// this daemon does not speak.
func staleIdle(role claim.Role) podUpdateRole {
	return podUpdateRole{role: role, state: supervise.StateIdle, session: true, inPod: true, contract: api.DaemonAPIVersion() - 1}
}

// reregistersStale is role's recorded session registering again on the contract it was seeded
// with, which this daemon does not speak: the machine reads the replacement hold there
// (supervise's staleRegistration), with no StalePlugin event.
func (r *podUpdateRig) reregistersStale(role claim.Role) {
	r.t.Helper()
	token, generation := r.tokens[role], r.claimOf(role).Generation
	r.handle(role, supervise.StreamHello{Claim: token, Generation: generation})
	r.handle(role, supervise.RequestRegister{Claim: token, Generation: generation, Session: "ses_" + string(role),
		SessionFile: "/sessions/" + string(role) + ".jsonl", CapabilityHash: []byte(role), PluginContract: api.DaemonAPIVersion() - 1})
}

// published is the hold role's machine publishes now, and the launch it holds.
func (r *podUpdateRig) published(role claim.Role) (supervise.RefreshHold, uint64) {
	r.t.Helper()
	m, ok := r.sup.Machine(r.tokens[role])
	if !ok {
		r.t.Fatalf("%s is not supervised", role)
	}
	v := m.View()
	return v.RefreshHold, v.RefreshHoldGeneration
}

// wantPublished fails the test unless role's machine publishes hold over launch 1.
func (r *podUpdateRig) wantPublished(role claim.Role, hold supervise.RefreshHold) {
	r.t.Helper()
	if got, generation := r.published(role); got != hold || generation != 1 {
		r.t.Fatalf("the %s's machine publishes the hold %q of launch %d, want %q of launch 1", role, got, generation, hold)
	}
}

// sweepTells is the sweep's teller over the claims the store holds now, as the orphan sweep's tick
// hands them to it (reconcileOrphans).
func (r *podUpdateRig) sweepTells() {
	r.t.Helper()
	claims, err := r.sup.EveryClaimOfProject(r.ctx)
	if err != nil {
		r.t.Fatalf("read the claims for the sweep: %v", err)
	}
	r.s.tellHeldRefreshes(r.ctx, claims)
}

// tellings is every refresh-held telling the rig's outbox holds, oldest first.
func (r *podUpdateRig) tellings() []tellerTold {
	r.t.Helper()
	return tellingsIn(r.t, r.pool)
}

// fullGate is a refresh gate whose every credit is held: it admits nothing.
type fullGate struct{}

func (fullGate) Admit() *supervise.RefreshCredit { return nil }

func (fullGate) Correct(int) {}

// A task that reaches an idle stale role whose process reports work of its own running relaunches
// nothing and waits (supervise's sendPending, staleRefusesClaim). With no StalePlugin event
// reaching that machine and no other event after the task, the sweep's teller alone, reading the
// hold the machine published at the process's re-registration, starts the hold and tells the
// owner once past the limit, naming the task that waits. A telling only the pass's post or an
// event could raise fails this test. Once the process reports that nothing of its own runs, the
// role is refreshed once, and the task goes to the relaunched process.
func TestATaskThatReachesAHeldIdleRoleWaitsAndTheSweepAloneTellsItsOwner(t *testing.T) {
	t.Parallel()
	worker := claim.RoleImplementer
	rig, posts := newHeldSweepRig(t, staleIdle(worker))
	reported := rig.reportsBackgroundWork(worker, "async-job")
	rig.reregistersStale(worker)
	rig.wantPublished(worker, supervise.HoldBackground)
	rig.handle(worker, supervise.RequestDeliver{Claim: rig.tokens[worker], Task: "implement the plan", ID: tellerTask,
		Phase: phase.Implementing, Generation: 1})
	if c := rig.claimOf(worker); c.Pending == nil || c.Pending.ID != tellerTask || !c.Pending.ConfirmedAt.IsZero() {
		t.Fatalf("the task the idle held role got = %+v, want %s waiting, never taken", c.Pending, tellerTask)
	}
	if sent := rig.workers[worker].Prompts(); len(sent) != 0 {
		t.Fatalf("the held role was sent %+v, want its task held back", sent)
	}

	rig.sweepTells()
	rig.clock.advance(tellerLimit)
	rig.sweepTells()
	if told := rig.tellings(); len(told) != 0 {
		t.Fatalf("at the limit the outbox holds the tellings %+v, want none", told)
	}
	rig.clock.advance(time.Second)
	rig.sweepTells()
	rig.clock.advance(time.Minute)
	rig.sweepTells()

	told := rig.tellings()
	if len(told) != 1 {
		t.Fatalf("past the limit the outbox holds %d tellings, want one: %+v", len(told), told)
	}
	wantSentences(t, told[0].notice.Reason, []string{
		"The plugin refresh of implementer on " + podUpdateIssue + " is held since " + podUpdateStart.Format(time.RFC3339) + ".",
		"The limit is " + tellerLimitText + ".",
		"Reason: the process reported that its background work runs.",
		"Last report: " + reported.Format(time.RFC3339) + ", background work runs (async-job).",
		"Task " + tellerTask + " (implementing) waits for the refresh.",
		"The hold continues and the work continues.",
		heldActions(endInTheSession, askToStop, askToSuspend, askFresh, moveToBacklog),
		heldLastSentence,
	})
	if got := posts.of(rig.tokens[worker]); len(got) != 0 {
		t.Fatalf("the held role's machine took StalePlugin events with the triggers %v, want none", got)
	}
	if c := rig.claimOf(worker); c.Generation != 1 || c.State != supervise.StateIdle || len(rig.rt.CallsOf("Resume")) != 0 {
		t.Fatalf("the told role is %s at launch %d with %d resumes, want it idle at launch 1 and never relaunched: the hold goes on", c.State, c.Generation, len(rig.rt.CallsOf("Resume")))
	}
	if p := rig.claimOf(worker).Pending; p == nil || p.ID != tellerTask {
		t.Fatalf("the task after the telling = %+v, want %s still waiting", p, tellerTask)
	}

	held := rig.workers[worker]
	rig.intoPod(worker, podUpdatePod)
	rig.reportsSettled(worker)
	if got := posts.of(rig.tokens[worker]); !slices.Equal(got, []string{"activity"}) {
		t.Fatalf("the settled report posted the held role's machine StalePlugin with the triggers %v, want one with the trigger activity", got)
	}
	rig.awaitClaim(worker, "the relaunch the settled report raised", func(c supervise.Claim) bool { return c.Generation == 2 })
	rig.registerInto(worker, podUpdatePod)
	testwait.Eventually(t, "the waiting task to be sent to the relaunched process", func() bool {
		return len(rig.workers[worker].Prompts()) != 0
	})
	if sent := rig.workers[worker].Prompts(); len(sent) != 1 || sent[0].DeliveryID != tellerTask {
		t.Fatalf("the relaunched process was sent %+v, want the task %s alone", sent, tellerTask)
	}
	if sent := held.Prompts(); len(sent) != 0 {
		t.Fatalf("the held process was sent %+v, want nothing", sent)
	}
	if c := rig.claimOf(worker); c.Generation != 2 || len(rig.launchesOf(worker)) != 1 || len(rig.rt.CallsOf("Resume")) != 1 {
		t.Fatalf("after the settled report the role is at launch %d with %d launches and %d resumes, want one refresh: launch 2, one launch, one resume",
			c.Generation, len(rig.launchesOf(worker)), len(rig.rt.CallsOf("Resume")))
	}
}

// A daemon with no workflow, whose supervision has no once-only queue of a workflow and keeps the
// hold in the daemon's own store (its supervisor's), tells the operator of the same idle held role
// whose task waits from the sweep alone, since no machine decision of this rig reaches the teller:
// no line at the limit, then one line of its log past it, naming the task and the operator's
// commands, however many sweeps follow, and no outbox row.
func TestADaemonWithNoWorkflowTellsTheOperatorOfAHeldIdleRoleFromTheSweep(t *testing.T) {
	t.Parallel()
	worker := claim.RoleImplementer
	rig := newPodUpdateRig(t, staleIdle(worker))
	rig.s.cfg.WorkerBackground = tellerLimit
	reported := rig.reportsBackgroundWork(worker, "async-job")
	rig.reregistersStale(worker)
	rig.wantPublished(worker, supervise.HoldBackground)
	rig.handle(worker, supervise.RequestDeliver{Claim: rig.tokens[worker], Task: "implement the plan", ID: tellerTask,
		Phase: phase.Implementing, Generation: 1})

	rig.sweepTells()
	rig.clock.advance(tellerLimit)
	rig.sweepTells()
	if lines := operatorLines(t, rig.logs); len(lines) != 0 {
		t.Fatalf("at the limit the daemon wrote %v to the operator, want nothing", lines)
	}
	rig.clock.advance(time.Second)
	rig.sweepTells()
	rig.clock.advance(time.Minute)
	rig.sweepTells()

	lines := operatorLines(t, rig.logs)
	if len(lines) != 1 {
		t.Fatalf("past the limit the daemon wrote %d lines to the operator, want one: %v", len(lines), lines)
	}
	if lines[0]["claim"] != string(rig.tokens[worker]) || lines[0]["task"] != tellerTask {
		t.Errorf("the line to the operator is %v, want it naming %s and the waiting task %s", lines[0], rig.tokens[worker], tellerTask)
	}
	telling, _ := lines[0]["telling"].(string)
	wantSentences(t, telling, []string{
		"The plugin refresh of implementer on " + podUpdateIssue + " is held since " + podUpdateStart.Format(time.RFC3339) + ".",
		"The limit is " + tellerLimitText + ".",
		"Reason: the process reported that its background work runs.",
		"Last report: " + reported.Format(time.RFC3339) + ", background work runs (async-job).",
		"Task " + tellerTask + " (implementing) waits for the refresh.",
		"The hold continues and the work continues.",
		operatorActions(rig.tokens[worker], false),
		heldLastSentence,
	})
	if told := rig.tellings(); len(told) != 0 {
		t.Errorf("the outbox holds the tellings %+v, want none in a daemon with no workflow", told)
	}
}

// reportsSettled is role's process reporting that nothing of its own runs, as the activity route
// takes the report of a stale claim: handed to the claim's machine (supervise.RequestActivity), then
// the claim's refresh raised with the trigger activity (raiseStaleRefresh), whose post is decided
// before it returns.
func (r *podUpdateRig) reportsSettled(role claim.Role) {
	r.t.Helper()
	c := r.claimOf(role)
	r.handle(role, supervise.RequestActivity{Claim: c.Token, Generation: c.Generation, Session: c.Session,
		Activity: claim.SessionActivity{At: r.clock.Now().UTC()}})
	r.s.raiseStaleRefresh(r.ctx, c.Token, "activity")
	r.awaitPosted(role)
}

// A hold of a failed read, whose store row reads settled while the refresh gate is full, is one
// the stale-plugin pass posts to no machine: it reads the row's report as settled and asks the gate
// for a credit it does not get. The sweep's teller reads the hold the machine published, never the
// row's, and tells it once past the limit; the machine's error is not published, so the
// telling names the failed read without it.
func TestAHeldRefreshOfAFailedReadIsToldByTheSweepWhileTheGateIsFull(t *testing.T) {
	t.Parallel()
	worker := claim.RoleImplementer
	first, posts := newHeldSweepRig(t, staleIdle(worker))
	first.sup.deps.ClaimActivity = func(context.Context, claim.Token, uint64) (supervise.ActivityReport, bool, error) {
		return supervise.ActivityReport{}, false, errors.New("the store did not answer within its bound")
	}
	rig := first.restart()
	rig.reportsNothingRunning(worker)
	settled := rig.clock.Now().UTC()
	rig.reregistersStale(worker)
	rig.wantPublished(worker, supervise.HoldReadFailed)
	rig.s.refreshGate = fullGate{}
	sweep := func() {
		claims, err := rig.sup.EveryClaimOfProject(rig.ctx)
		if err != nil {
			t.Fatalf("read the claims for the sweep: %v", err)
		}
		rig.s.refreshStalePlugins(rig.ctx, claims, "sweep")
		rig.s.tellHeldRefreshes(rig.ctx, claims)
	}

	sweep()
	rig.clock.advance(tellerLimit + time.Second)
	sweep()
	sweep()

	if got := posts.of(rig.tokens[worker]); len(got) != 0 {
		t.Fatalf("the pass posted the held role StalePlugin with the triggers %v, want none while its gate is full", got)
	}
	told := rig.tellings()
	if len(told) != 1 {
		t.Fatalf("past the limit the outbox holds %d tellings, want one: %+v", len(told), told)
	}
	wantSentences(t, told[0].notice.Reason, []string{
		"The plugin refresh of implementer on " + podUpdateIssue + " is held since " + podUpdateStart.Format(time.RFC3339) + ".",
		"The limit is " + tellerLimitText + ".",
		"Reason: the daemon could not read the last report of the process.",
		"Last report: " + settled.Format(time.RFC3339) + ", no background work runs.",
		"No task waits for the refresh.",
		"The hold continues and the work continues.",
		heldActions(endInTheSession, askToStop, askToSuspend, askFresh, moveToBacklog),
		heldLastSentence,
	})
}

// A held role that a stop, a suspension or a relaunch leaves with no process, no capability or
// another launch is told nothing after that, however far past the limit the sweep runs; the
// launch's start stays in the store, read no more.
func TestAHeldRefreshOfARoleThatLeftItsProcessIsToldNoMore(t *testing.T) {
	t.Parallel()
	worker := claim.RoleImplementer
	for _, tc := range []struct {
		name  string
		leave func(rig *podUpdateRig)
	}{
		{name: "the operator's stop", leave: func(rig *podUpdateRig) {
			rig.handle(worker, supervise.RequestStop{Claim: rig.tokens[worker], By: supervise.SuspendedByOperator})
		}},
		{name: "the operator's suspension", leave: func(rig *podUpdateRig) { rig.suspendByOperator(worker) }},
		{name: "a relaunch that ends with its pod", leave: func(rig *podUpdateRig) { rig.displacedInto(worker, podUpdatePod) }},
		{name: "a retry of the stopped role", leave: func(rig *podUpdateRig) {
			rig.handle(worker, supervise.RequestStop{Claim: rig.tokens[worker], By: supervise.SuspendedByOperator})
			rig.rt.ScriptResume(fake.SpawnResult{Locator: *podUpdateLocator(rig.tokens[worker], podUpdateIssue, podUpdatePod)})
			rig.handle(worker, supervise.RequestRetry{Claim: rig.tokens[worker]})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig, _ := newHeldSweepRig(t, staleIdle(worker))
			rig.reportsBackgroundWork(worker, "async-job")
			rig.reregistersStale(worker)
			rig.wantPublished(worker, supervise.HoldBackground)
			rig.sweepTells()

			tc.leave(rig)
			if hold, _ := rig.published(worker); hold != supervise.HoldNone {
				t.Fatalf("the %s's machine still publishes the hold %q, want none", worker, hold)
			}
			rig.clock.advance(tellerLimit + time.Minute)
			rig.sweepTells()
			if told := rig.tellings(); len(told) != 0 {
				t.Fatalf("past the limit the outbox holds the tellings %+v, want none", told)
			}
			if hold, kept := holdIn(t, rig.pool, rig.tokens[worker], 1); !kept || !hold.HeldSince.Equal(podUpdateStart) || !hold.ToldAt.IsZero() {
				t.Fatalf("the ended launch's hold = %+v (kept %t), want its start kept and never told", hold, kept)
			}
		})
	}
}

// A held claim whose suspension waits for its turn's end still runs its process in that turn, so
// past the limit it is told once, as any held role.
func TestAHeldRefreshWhoseSuspensionWaitsForItsTurnsEndIsTold(t *testing.T) {
	t.Parallel()
	worker := claim.RoleImplementer
	rig, _ := newHeldSweepRig(t, staleIdle(worker))
	rig.envoyTurn(worker)
	claims, err := rig.sup.EveryClaimOfProject(rig.ctx)
	if err != nil {
		t.Fatalf("read the claims for the sweep: %v", err)
	}
	rig.s.refreshStalePlugins(rig.ctx, claims, "sweep")
	rig.awaitPosted(worker)
	rig.wantPublished(worker, supervise.HoldTurn)
	rig.sweepTells()
	// The machine answers a suspension it holds for the turn's end with that wait, which is no
	// failure of this case: the state below is what it decided.
	_ = rigMachine(rig, worker).Handle(rig.ctx, supervise.RequestSuspend{Claim: rig.tokens[worker], By: supervise.SuspendedByOperator})
	if c := rig.claimOf(worker); c.State != supervise.StateWorking || !c.SuspensionHeld {
		t.Fatalf("the suspended role is %s (suspension held %t), want it still in its turn with its suspension waiting", c.State, c.SuspensionHeld)
	}
	rig.clock.advance(tellerLimit + time.Second)
	rig.sweepTells()
	rig.sweepTells()
	told := rig.tellings()
	if len(told) != 1 {
		t.Fatalf("past the limit the outbox holds %d tellings, want one: %+v", len(told), told)
	}
	wantSentences(t, told[0].notice.Reason, []string{
		"The plugin refresh of implementer on " + podUpdateIssue + " is held since " + podUpdateStart.Format(time.RFC3339) + ".",
		"The limit is " + tellerLimitText + ".",
		"Reason: the role is in a turn.",
		"Last report: none for this launch.",
		"No task waits for the refresh.",
		"The hold continues and the work continues.",
		heldActions(endInTheSession, askToStop, askToSuspend, askFresh, moveToBacklog),
		heldLastSentence,
	})
}

// A claim on this daemon's contract, and a stale one whose report says nothing of its own runs,
// which the pass admits and relaunches, hold nothing: the sweep tells nothing however long it runs,
// and the store keeps no hold of either.
func TestNoRefreshThatIsNotHeldIsTold(t *testing.T) {
	t.Parallel()
	rig, _ := newHeldSweepRig(t, readyWorker(claim.RoleReviewer), staleIdle(claim.RoleImplementer))
	rig.reportsNothingRunning(claim.RoleImplementer)
	claims, err := rig.sup.EveryClaimOfProject(rig.ctx)
	if err != nil {
		t.Fatalf("read the claims for the sweep: %v", err)
	}
	rig.s.refreshStalePlugins(rig.ctx, claims, "sweep")
	rig.awaitClaim(claim.RoleImplementer, "the settled stale role to be relaunched", func(c supervise.Claim) bool { return c.Generation == 2 })
	for range 2 {
		rig.sweepTells()
		rig.clock.advance(tellerLimit + time.Second)
	}
	if told := rig.tellings(); len(told) != 0 {
		t.Fatalf("the outbox holds the tellings %+v, want none", told)
	}
	for _, role := range []claim.Role{claim.RoleReviewer, claim.RoleImplementer} {
		for _, generation := range []uint64{1, 2} {
			if hold, kept := holdIn(t, rig.pool, rig.tokens[role], generation); kept {
				t.Fatalf("the store keeps the hold %+v of the %s, want none", hold, role)
			}
		}
	}
}

// No claim the stale-plugin lane leaves alone is ever held, so none is told and the store keeps no
// hold of it: a role whose launch installs no plugin (a Claude Code worker in an issue pod),
// any stale role of a daemon that can relaunch onto no plugin, and the controller, whose relaunch is
// never held.
func TestAHeldRefreshIsNeverToldOfAClaimTheLaneLeavesAlone(t *testing.T) {
	t.Parallel()
	worker := claim.RoleImplementer
	for _, tc := range []struct {
		name string
		// rig builds the case's rig, whose worker reported work of its own running.
		rig func(t *testing.T) *podUpdateRig
	}{
		{name: "a launch that installs no plugin", rig: func(t *testing.T) *podUpdateRig {
			rig, _ := newHeldSweepRig(t, staleIdle(worker))
			rig.s.cfg.WorkerBackends = map[claim.Role]runtime.Backend{worker: runtime.BackendClaude}
			return rig
		}},
		{name: "a daemon that can relaunch onto no plugin", rig: func(t *testing.T) *podUpdateRig {
			first, _ := newHeldSweepRig(t, staleIdle(worker))
			first.sup.deps.PluginRelaunchable = false
			first.s.plan.pluginRelaunchable = false
			return first.restart()
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := tc.rig(t)
			rig.reportsBackgroundWork(worker, "async-job")
			rig.handle(worker, supervise.StreamHello{Claim: rig.tokens[worker], Generation: 1})
			if err := rigMachine(rig, worker).Handle(rig.ctx, supervise.RequestRegister{Claim: rig.tokens[worker], Generation: 1,
				Session: "ses_" + string(worker), SessionFile: "/sessions/" + string(worker) + ".jsonl", CapabilityHash: []byte(worker),
				PluginContract: api.DaemonAPIVersion() - 1}); err != nil {
				t.Fatalf("the stale registration was refused: %v", err)
			}
			for range 2 {
				claims, err := rig.sup.EveryClaimOfProject(rig.ctx)
				if err != nil {
					t.Fatalf("read the claims for the sweep: %v", err)
				}
				rig.s.refreshStalePlugins(rig.ctx, claims, "sweep")
				rig.s.tellHeldRefreshes(rig.ctx, claims)
				rig.clock.advance(tellerLimit + time.Second)
			}
			if hold, _ := rig.published(worker); hold != supervise.HoldNone {
				t.Fatalf("the worker's machine publishes the hold %q, want none", hold)
			}
			if told := rig.tellings(); len(told) != 0 {
				t.Fatalf("the outbox holds the tellings %+v, want none", told)
			}
			if hold, kept := holdIn(t, rig.pool, rig.tokens[worker], 1); kept {
				t.Fatalf("the store keeps the hold %+v, want none", hold)
			}
		})
	}
	t.Run("the controller", func(t *testing.T) {
		t.Parallel()
		rig, _ := newHeldSweepRig(t)
		controller := claim.RoleController
		rig.adoptsStaleController()
		rig.reportsBackgroundWork(controller, "async-job")
		for range 2 {
			claims, err := rig.sup.EveryClaimOfProject(rig.ctx)
			if err != nil {
				t.Fatalf("read the claims for the sweep: %v", err)
			}
			rig.s.refreshStalePlugins(rig.ctx, claims, "sweep")
			rig.awaitPosted(controller)
			if hold, _ := rig.published(controller); hold != supervise.HoldNone {
				t.Fatalf("the controller's machine publishes the hold %q, want none", hold)
			}
			rig.s.tellHeldRefreshes(rig.ctx, claims)
			rig.clock.advance(tellerLimit + time.Second)
		}
		if told := rig.tellings(); len(told) != 0 {
			t.Fatalf("the outbox holds the tellings %+v, want none", told)
		}
		if hold, kept := holdIn(t, rig.pool, rig.tokens[controller], 1); kept {
			t.Fatalf("the store keeps the hold %+v of the controller, want none", hold)
		}
	})
}

// adoptsStaleController stores the project controller's claim and gives the rig's supervisor its
// machine, as a boot restores it: idle in a Sandbox of its own, its session registered on a plugin
// contract this daemon does not speak. The rig names it by its role from then on.
func (r *podUpdateRig) adoptsStaleController() {
	r.t.Helper()
	token := claim.ControllerToken(podUpdateProject)
	const pod = "5b8e2f14-7c3a-4d91-b6e0-2a9f4c1d7e38"
	c := supervise.Claim{Token: token, Project: podUpdateProject, Role: claim.RoleController, Generation: 1, State: supervise.StateIdle,
		Session: "ses_controller", SessionFile: "/sessions/controller.jsonl", CapabilityHash: []byte(claim.RoleController),
		PluginContract: api.DaemonAPIVersion() - 1,
		Locator: &runtime.Locator{Runtime: runtime.RuntimeSandbox, Claim: token, Incarnation: runtime.SandboxIncarnation(pod, 1),
			Sandbox: &runtime.SandboxLocator{Namespace: "legion", Name: "legion-" + podUpdateProject + "-controller", PodUID: pod,
				Container: runtime.ControllerPodContainer, Generation: 1}}}
	if err := r.st.PutClaim(r.ctx, c); err != nil {
		r.t.Fatalf("store the controller's claim: %v", err)
	}
	if _, err := r.sup.restore(r.ctx, []supervise.Claim{c}); err != nil {
		r.t.Fatalf("restore the controller's claim: %v", err)
	}
	r.tokens[claim.RoleController] = token
}

// rigMachine is role's machine in rig.
func rigMachine(rig *podUpdateRig, role claim.Role) *supervise.Machine {
	rig.t.Helper()
	m, ok := rig.sup.Machine(rig.tokens[role])
	if !ok {
		rig.t.Fatalf("%s is not supervised", role)
	}
	return m
}

// A held current-phase worker whose report of running work stands past the limit is told twice in
// the one sweep, each of its own kind: the refresh-held telling of the hold, and the silence
// sweep's worker-background-stalled notice of the job's age, which reads no hold.
func TestAHeldCurrentPhaseWorkerIsToldOfItsHoldBesideItsJobsAge(t *testing.T) {
	t.Parallel()
	worker := claim.RoleImplementer
	stale := silentWorker(worker)
	stale.contract = api.DaemonAPIVersion() - 1
	rig, _ := newHeldSweepRig(t, stale)
	rig.assigns(worker, silenceEntry)
	rig.goesQuiet(worker)
	rig.reportsBackgroundWork(worker, "async-job")
	sweep := func() {
		claims, err := rig.sup.EveryClaimOfProject(rig.ctx)
		if err != nil {
			t.Fatalf("read the claims for the sweep: %v", err)
		}
		rig.s.refreshStalePlugins(rig.ctx, claims, "sweep")
		rig.awaitPosted(worker)
		rig.s.tellHeldRefreshes(rig.ctx, claims)
		rig.s.tellSilentPhaseWorkers(rig.ctx, claims)
	}
	sweep()
	rig.wantPublished(worker, supervise.HoldBackground)
	rig.clock.advance(tellerLimit + time.Minute)
	sweep()
	sweep()

	var kinds []record.NoticeKind
	for _, notice := range rig.silenceNotices() {
		kinds = append(kinds, notice.Kind)
	}
	slices.Sort(kinds)
	if want := []record.NoticeKind{record.RefreshHeldNotice, record.WorkerBackgroundStalledNotice}; !slices.Equal(kinds, want) {
		t.Fatalf("the notices of %s are of the kinds %v, want one of each of %v", podUpdateIssue, kinds, want)
	}
}
