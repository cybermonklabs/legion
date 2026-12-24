package daemon

// A claim of a role the issue's pod was built without, launched with no start row: an operator's
// spawn, a resume, the boot's launch of an unfinished claim. The runtime refuses such a launch
// with a wait that names the pod (runtime.AwaitsPodUpdate, an AwaitingPodRound too), so the
// machine charges nothing, tries again every minute and keeps the pod on the claim, and the walk
// opens the pod's round through that claim over a reason of runtime.DriftRoles. And the decline
// of the pod on record, one row of the issue whoever wrote it, holds that round back only where
// its read came after the oldest wait on the pod began; where it does, the controller is told
// once.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// checkerRolesDrift is what the Sandbox runtime's PodDrift reads of the rig's pod for the
// checker's own claim, a role the pod was built without (rolesDrift).
const checkerRolesDrift = "roles implementer, without checker"

// refuseRoleThePodLacks makes every launch of role's claim, a Spawn or a Resume, the Sandbox
// runtime's refusal of a role the pod was built without (runtime.AwaitsPodUpdate), naming
// podUpdatePod by the claim's locator at that launch's own generation, and scripts the drift that
// runtime reads of that locator for the claim's role.
func (r *podUpdateRig) refuseRoleThePodLacks(role claim.Role) {
	r.t.Helper()
	token := r.tokens[role]
	refuse := func(method string) func(context.Context) error {
		return func(context.Context) error {
			launches := r.rt.CallsOf(method)
			spec := launches[len(launches)-1].Spec
			if spec.Claim != token {
				return nil
			}
			return fmt.Errorf("launch %s: %w", token, runtime.AwaitsPodUpdate(awaitedLocator(token, podUpdatePod, spec.Generation), podUpdateIssue, string(role)))
		}
	}
	r.rt.OnResume, r.rt.OnSpawn = refuse("Resume"), refuse("Spawn")
	r.rt.ScriptPodDrift(token, runtime.DriftReason{Kind: runtime.DriftRoles, Text: checkerRolesDrift})
	r.rt.ScriptPodRepository(token, podUpdateRepo)
}

// operatorSpawns is the operator's spawn of the checker on the rig's issue (api's spawn): the
// claim is created queued and launched at once, with no outbox row. It answers the launch's error.
func (r *podUpdateRig) operatorSpawns() error {
	r.t.Helper()
	token := mustClaimToken(r.t, podUpdateIssue, checkerRole)
	r.tokens[checkerRole] = token
	r.refuseRoleThePodLacks(checkerRole)
	m, _, err := createPinnedForTest(r.t, r.sup, r.ctx, supervise.Claim{Token: token, Project: podUpdateProject, Tree: podUpdateIssue, Issue: podUpdateIssue,
		Role: checkerRole, State: supervise.StateQueued}, "")
	if err != nil {
		r.t.Fatalf("create the checker's claim: %v", err)
	}
	return m.Handle(r.ctx, supervise.RequestSpawn{Claim: token, Exempt: true})
}

// operatorResumes is the operator's resume of the checker's claim, seeded suspended by the
// operator with no process (resume_agent, the operator's resume): a launch with no outbox row. It
// answers the launch's error.
func (r *podUpdateRig) operatorResumes() error {
	r.t.Helper()
	r.refuseRoleThePodLacks(checkerRole)
	m, ok := r.sup.Machine(r.tokens[checkerRole])
	if !ok {
		r.t.Fatal("the checker is not supervised")
	}
	return m.Handle(r.ctx, supervise.RequestResume{Claim: r.tokens[checkerRole], By: supervise.SuspendedByOperator})
}

// suspendedChecker is the checker's claim suspended by the operator, with no session and no
// process: the claim a resume launches.
func suspendedChecker() podUpdateRole {
	return podUpdateRole{role: checkerRole, state: supervise.StateSuspended, suspendedBy: supervise.SuspendedByOperator}
}

// wantCheckerWaitsUncharged holds err, the checker's refused launch, to the runtime's wait for the
// pod's round, and the claim after it to that wait (wantCheckerAwaitsUncharged).
func (r *podUpdateRig) wantCheckerWaitsUncharged(what string, err error) {
	r.t.Helper()
	if !errors.Is(err, runtime.ErrAwaitingPodRound) {
		r.t.Fatalf("%s answered %v, want the runtime's wait for the pod's round", what, err)
	}
	r.wantCheckerAwaitsUncharged(what)
}

// wantCheckerAwaitsUncharged holds the checker's claim to a wait for the pod's round that charged
// nothing and keeps the pod it waits on.
func (r *podUpdateRig) wantCheckerAwaitsUncharged(what string) {
	r.t.Helper()
	c := r.claimOf(checkerRole)
	if c.Budgets.LaunchFailures != 0 || c.State == supervise.StateFailed || c.Locator != nil || podOf(c.AwaitsPod) != podUpdatePod {
		r.t.Fatalf("after %s the checker is %s with %d launch failures, process %+v, waiting on %+v; want no failure charged, no process and the pod %s",
			what, c.State, c.Budgets.LaunchFailures, c.Locator, c.AwaitsPod, podUpdatePod)
	}
}

// An operator's spawn and a resume of the checker into a pod built before the deployment defined
// it are each refused with a wait that names the pod: the machine charges nothing, tries again
// every minute, still charging nothing, and keeps the pod on the claim, and the sweep opens the
// pod's round through that claim over the reason the runtime reads of the pod for the checker, of
// runtime.DriftRoles and with no mark of a drift that breaks. So it does where the checker is the
// issue's only claim: the claim in its retries records the pod, so the round finds it. The control
// is the refusal as it stood, a plain runtime.ErrAwaitsPodUpdate (runtime.AwaitsPodUpdate
// reverted), which the machine charges as a launch failure and fails the claim on, recording no
// pod.
func TestAClaimOfARoleThePodLacksWaitsUnchargedAndOpensARound(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		roles  []podUpdateRole
		launch func(*podUpdateRig) error
		member claim.Role
	}{
		{name: "an operator's spawn", roles: []podUpdateRole{readyWorker(claim.RoleImplementer)},
			launch: (*podUpdateRig).operatorSpawns, member: claim.RoleImplementer},
		{name: "a resume", roles: []podUpdateRole{readyWorker(claim.RoleImplementer), suspendedChecker()},
			launch: (*podUpdateRig).operatorResumes, member: claim.RoleImplementer},
		{name: "an operator's spawn of the issue's only claim", launch: (*podUpdateRig).operatorSpawns, member: checkerRole},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := podBuiltBeforeChecker(t, tc.roles...)
			rig.wantCheckerWaitsUncharged(tc.name, tc.launch(rig))
			spawns, resumes := len(rig.rt.CallsOf("Spawn")), len(rig.rt.CallsOf("Resume"))
			rig.retryLaunch()
			if after := len(rig.rt.CallsOf("Spawn")) + len(rig.rt.CallsOf("Resume")); after != spawns+resumes+1 {
				t.Fatalf("the minute's retry asked the runtime for %d launches, want one", after-spawns-resumes)
			}
			rig.wantCheckerAwaitsUncharged("the minute's retry of " + tc.name)

			rig.tick()
			opened := rig.awaitRound(tc.member, podUpdateRound)
			if opened.UpdateReasons != checkerRolesDrift || runtime.Breaks(opened.UpdateReasons) {
				t.Errorf("the round records reasons %q, want %q read through the waiting checker, with no mark of a drift that breaks",
					opened.UpdateReasons, checkerRolesDrift)
			}
		})
	}
}

// declineWriter is one writer of the issue's decline row, which the walk reads as one row whoever
// wrote it (podKeepStands): a round's keep and the close of a left pod, each over the rig's pod for
// a commit origin does not hold.
type declineWriter struct {
	name  string
	write func(*podUpdateRig, time.Time)
}

var declineWriters = []declineWriter{
	{name: "a round's keep", write: func(r *podUpdateRig, at time.Time) {
		r.t.Helper()
		if _, err := r.st.DeclinePodReplacement(r.ctx, podUpdateProject, podUpdateIssue, declineOf(claim.RoleImplementer, podUpdatePod, at, roundUnpushed, nil)); err != nil {
			r.t.Fatalf("record a round's keep of the pod: %v", err)
		}
	}},
	{name: "a left pod's close", write: func(r *podUpdateRig, at time.Time) {
		r.t.Helper()
		if _, err := r.st.DeclineLeftPodClose(r.ctx, podUpdateProject, podUpdateIssue, declineOf(claim.RoleImplementer, podUpdatePod, at, roundUnpushed, nil)); err != nil {
			r.t.Fatalf("record a left pod's close declined: %v", err)
		}
	}},
}

// podWaitHeldNotices is each pod-wait-held notice queued for the controller of the rig's issue.
func (r *podUpdateRig) podWaitHeldNotices() []record.ControllerNotice {
	r.t.Helper()
	var held []record.ControllerNotice
	for _, notice := range r.notices() {
		if notice.Kind == record.PodWaitHeldNotice {
			held = append(held, notice)
		}
	}
	return held
}

// wantPodWaitToldNothing holds the rig's issue to no pod-wait-held notice queued for its controller.
func (r *podUpdateRig) wantPodWaitToldNothing(what string) {
	r.t.Helper()
	if notices := r.podWaitHeldNotices(); len(notices) != 0 {
		r.t.Errorf("%s: the controller was told %+v, want nothing", what, notices)
	}
}

// A decline of the pod whose read came before a start or a claim of the checker began to wait on
// it holds no round back: nothing asked the roles to push for that wait, so the round opens at the
// first sweep, whichever writer's row stands. A decline read after the wait began holds the round
// back for as long as it stands. A start's wait is dated by its row's awaits_pod_since, not by its
// created_at.
func TestADeclineHoldsBackOnlyTheRoundOfAWaitThatBeganBeforeItsRead(t *testing.T) {
	t.Parallel()
	waits := []struct {
		name string
		wait func(*podUpdateRig)
	}{
		{name: "a start that waits", wait: func(r *podUpdateRig) { r.startWaits(checkerRole, checkerWaits, true) }},
		{name: "a claim that waits", wait: func(r *podUpdateRig) { r.wantCheckerWaitsUncharged("the operator's spawn", r.operatorSpawns()) }},
	}
	for _, writer := range declineWriters {
		for _, w := range waits {
			t.Run(w.name+" after "+writer.name, func(t *testing.T) {
				t.Parallel()
				rig := podBuiltBeforeChecker(t, readyWorker(claim.RoleImplementer))
				writer.write(rig, rig.clock.Now())
				rig.clock.advance(time.Minute)
				w.wait(rig)
				rig.tick()
				rig.awaitRound(claim.RoleImplementer, podUpdateRound)
				rig.wantPodWaitToldNothing("the round opened")
			})
			t.Run(writer.name+" after "+w.name, func(t *testing.T) {
				t.Parallel()
				rig := podBuiltBeforeChecker(t, readyWorker(claim.RoleImplementer))
				w.wait(rig)
				rig.clock.advance(time.Minute)
				writer.write(rig, rig.clock.Now())
				rig.sweepsSettled(2)
				rig.noRoundOver("while a decline read after the wait began stands", claim.RoleImplementer)
				rig.wantPodWaitToldNothing("two sweeps while the decline stands")
			})
		}
	}
}

func TestANoReaderDeclineKeepsAWaitingPod(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		knownWork bool
	}{
		{name: "no known work"},
		{name: "known work", knownWork: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := podBuiltBeforeChecker(t, readyWorker(claim.RoleImplementer))
			rig.startWaits(checkerRole, checkerWaits, true)
			rig.clock.advance(time.Minute)
			if tc.knownWork {
				declineWriters[0].write(rig, rig.clock.Now())
			}
			work, err := rig.st.DeclinedWorkOf(rig.ctx, podUpdateProject, podUpdateIssue, podUpdatePod)
			if err != nil {
				t.Fatal(err)
			}
			declined, err := noReaderDecline(podUpdateIssue, claim.RoleImplementer, store.PodReleaseUpdateRound, rig.clock.Now(),
				noReaderRead(podUpdateIssue, podUpdatePod), work)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := rig.st.DeclinePodReplacement(rig.ctx, podUpdateProject, podUpdateIssue, declined); err != nil {
				t.Fatal(err)
			}
			rig.clock.advance(2 * pods.DeclineUnreadRetry)
			rig.sweepsSettled(2)
			rig.noRoundOver("while the no-reader decline stands", claim.RoleImplementer)
			rig.wantPodWaitToldNothing("two sweeps while the no-reader decline stands")
		})
	}
}

// projectPause is the daemon's half of a pause of the rig's project over the rig's store, records
// and supervisor, as openSupervision builds it, and the machines' flag and stop transaction
// (supervise.Deps.Paused, PauseStopped) that it hands them: open is the pause the flag reads open,
// 0 for none. A machine takes its deps when it is made, so only a claim made after this call stops
// for a pause through that transaction.
func (r *podUpdateRig) projectPause(open *atomic.Int64) *projectPause {
	r.t.Helper()
	pods, err := r.st.PodRecordsOf("LEGION")
	if err != nil {
		r.t.Fatalf("read the pod records of LEGION: %v", err)
	}
	p := &projectPause{ctx: r.ctx, store: r.st, records: projectRecords{Store: r.records, project: "LEGION"}, pods: pods,
		project: "LEGION", token: podUpdateProject, now: r.clock.Now, log: quietLogger(),
		workflow: &workflowRuntime{pool: r.pool, log: quietLogger()}, supervisor: r.sup}
	r.sup.deps.Paused = func() (int64, bool) {
		id := open.Load()
		return id, id > 0
	}
	r.sup.deps.PauseStopped = p.stopped
	return p
}

// startRow is the supervise start row of role queued on the rig's issue.
func (r *podUpdateRig) startRow(role claim.Role) record.OutboxRow {
	r.t.Helper()
	for _, row := range r.rows(record.OutboxKindSupervise) {
		var start record.SuperviseRequest
		if err := json.Unmarshal(row.Payload, &start); err != nil {
			r.t.Fatalf("decode supervise row %d: %v", row.ID, err)
		}
		if row.Issue == podUpdateIssue && start.Op == "start" && string(start.Role) == string(role) {
			return row
		}
	}
	r.t.Fatalf("no start of %s is queued on %s", role, podUpdateIssue)
	return record.OutboxRow{}
}

func (r *podUpdateRig) fenceTry(row record.OutboxRow, role claim.Role) (record.OutboxRow, error) {
	r.t.Helper()
	return r.fenceTryIn(row, claim.Agent(role), role)
}

// fenceTryIn is fenceTry for a start that runs in slot, the slot of the claim it names
// (claim.ResolveSlot), which the fence judges with the start's role (runtime.OtherSlot,
// runtime.JudgedRole): a keyed agent's start of one role in another role's slot reads the plan.
func (r *podUpdateRig) fenceTryIn(row record.OutboxRow, slot claim.Agent, role claim.Role) (record.OutboxRow, error) {
	r.t.Helper()
	lane := &outbox{log: quietLogger(), pool: r.pool, dispatchProject: "LEGION", records: r.records, supervisor: r.sup,
		project: podUpdateProject, now: r.clock.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: r.clock.Now}
	err := lane.roleWaitsForItsPod(r.ctx, row, record.Issue{Key: podUpdateIssue, Tree: podUpdateIssue, Project: "LEGION"}, slot, role)
	if err != nil {
		row = retriedAfter(row, err, time.Now().UTC())
		r.startTried(row.ID, row.LastError, errors.Is(err, runtime.ErrAwaitsPodUpdate))
	}
	return row, err
}

// A project's pause stops the checker's claim while its launch waits on the pod, a pod built
// before the deployment defined the checker: the stop transaction lets the wait go, holds the pod,
// owes the checker a launch and queues it as the pause's wake start, since the issue has a record.
// The project resumes. The resume ends no hold of a pod in which no role is live
// (store.Store.EndLivePausePodHold), so the hold stands. Where the checker is the one launch the
// pause owes in the pod, the store names it as the one role that still needs the pod
// (store.PausePodHold.RolesOnly), and the pod lacks it, so the walk reads the hold as unused.
// When the pause also owes a launch to the implementer, a role the pod has, the hold stands until
// that role is ready in the pod.
func TestAPauseHoldOfAPodWhoseOnlyOwedLaunchesAreRolesItLacksHoldsNothingAfterTheResume(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name            string
		implementerOwed bool
	}{
		{name: "the checker is the one launch owed"},
		{name: "the implementer is owed a launch too", implementerOwed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := podBuiltBeforeChecker(t, suspendedRole(claim.RoleImplementer, supervise.SuspendedByDaemon))
			var open atomic.Int64
			pauses := rig.projectPause(&open)
			rig.wantCheckerWaitsUncharged("the operator's spawn", rig.operatorSpawns())

			held := openLegionPause(t, rig.pool, rig.clock.Now())
			open.Store(held)
			// The stop meets the launch's wait for its retry, which it holds until that retry runs
			// the stop in place of the launch, as the outbox's `pause_stop` row waits for it.
			if err := rig.machineOf(checkerRole).Handle(rig.ctx, supervise.RequestSuspend{Claim: rig.tokens[checkerRole],
				By: supervise.SuspendedByReleased, Pause: held, Reason: "the project is paused"}); err != nil && !errors.Is(err, supervise.ErrSuspendHeld) {
				t.Fatalf("the pause's stop of the checker: %v", err)
			}
			rig.retryLaunch()
			if c := rig.claimOf(checkerRole); c.State != supervise.StateSuspended || c.AwaitsPod != nil {
				t.Fatalf("after the pause's stop the checker is %s waiting on %+v, want suspended and waiting on nothing", c.State, c.AwaitsPod)
			}
			if end := podHoldEnd(t, rig.pool, podUpdateIssue); end != "" {
				t.Fatalf("after the pause's stop the pod's hold ended as %q, want it standing", end)
			}
			if tc.implementerOwed {
				if err := pauses.stopped(rig.ctx, rig.claimOf(claim.RoleImplementer), supervise.PauseStop{Pause: held, LaunchOwed: true}); err != nil {
					t.Fatalf("the pause's stop of the implementer: %v", err)
				}
			}
			rig.clock.advance(time.Minute)
			endLegionPause(t, rig.pool, held, rig.clock.Now())
			open.Store(0)
			pauses.Resumed(rig.ctx, store.Pause{ID: held, Project: "LEGION"})
			if end := podHoldEnd(t, rig.pool, podUpdateIssue); end != "" {
				t.Fatalf("the resume ended the pod's hold as %q, want it standing: no role of the pod is live", end)
			}
			if !tc.implementerOwed {
				hold, stands, err := rig.st.PausePodHoldOf(rig.ctx, "LEGION", podUpdateIssue)
				if err != nil || !stands || !slices.Equal(hold.RolesOnly, []claim.Role{checkerRole}) {
					t.Fatalf("after the resume the pod's hold stands = %t (%v) and only %v still need it; want it standing for the checker alone", stands, err, hold.RolesOnly)
				}
			}

			if _, err := rig.fenceTry(rig.startRow(checkerRole), checkerRole); !errors.Is(err, runtime.ErrAwaitsPodUpdate) {
				t.Fatalf("the try of the checker's pause-wake start answered %v, want a wait for the pod", err)
			}
			rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
			rig.sweepsSettled(2)
			if !tc.implementerOwed {
				rig.wantPodWaitToldNothing("two sweeps after the resume, while the hold that only the checker, a role the pod lacks, needs holds nothing")
				return
			}
			if end := podHoldEnd(t, rig.pool, podUpdateIssue); end != "" {
				t.Fatalf("after the resume the pod's hold ended as %q, want it standing until the implementer is ready", end)
			}
			rig.wantPodWaitToldNothing("two sweeps while the hold of the ended pause stands")
		})
	}
}

func TestAStartWaitingOnAHeldPodWithOnlyRetiredClaimsStaysWaiting(t *testing.T) {
	t.Parallel()
	rig := podBuiltBeforeChecker(t, podUpdateRole{role: claim.RoleImplementer, state: supervise.StateRetired})
	held := openLegionPause(t, rig.pool, rig.clock.Now())
	holdLegionPod(t, rig.st, held, podUpdateIssue, rig.clock.Now())
	rig.clock.advance(time.Minute)
	endLegionPause(t, rig.pool, held, rig.clock.Now())

	rig.startWaits(checkerRole, "", false)
	// The pause held the checker's start, and the resume marked it so, as it marks each row the
	// pause held (record.Postgres.MarkPauseHeldRows): the row is still queued.
	if _, err := rig.pool.Exec(rig.ctx, `update outbox set held_by_pause = $2 where id = $1`, rig.startRow(checkerRole).ID, held); err != nil {
		t.Fatalf("mark the checker's start held by pause %d: %v", held, err)
	}
	if hold, stands, err := rig.st.PausePodHoldOf(rig.ctx, "LEGION", podUpdateIssue); err != nil || !stands || !hold.UnusedSince.IsZero() {
		t.Fatalf("the pod's hold = %+v, %t, %v; want it standing over a pod the held start still needs", hold, stands, err)
	}
	if _, err := rig.fenceTry(rig.startRow(checkerRole), checkerRole); !errors.Is(err, runtime.ErrAwaitsPodUpdate) {
		t.Fatalf("the try of the checker's start answered %v, want a wait for the pod", err)
	}
	rig.wantPodWaitToldNothing("the start's fence while a pause's hold keeps the pod")

	rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
	rig.sweepsSettled(2)
	rig.wantPodWaitToldNothing("two sweeps while the hold of the ended pause stands")
}

// A round that only a claim's wait opened, open at a restart: the restarted daemon forgets the pod
// the claim waits on (supervise.Claim.AwaitsPod is memory only), so its first sweep reads drift
// that only drains and ends the round with no replacement. The claim's next launch, the boot's
// launch of an unfinished claim with no start row, is refused for the pod again and records the
// pod, and the sweeps after it open the round again.
func TestARoundOnlyAClaimsWaitOpenedOpensAgainAfterARestart(t *testing.T) {
	t.Parallel()
	rig := podBuiltBeforeChecker(t, readyWorker(claim.RoleImplementer))
	rig.wantCheckerWaitsUncharged("the operator's spawn", rig.operatorSpawns())
	rig.tick()
	rig.awaitRound(claim.RoleImplementer, podUpdateRound)

	next := rig.restart()
	for _, token := range next.tokens {
		next.rt.ScriptPodDrift(token)
		next.rt.ScriptPodRepository(token, podUpdateRepo)
	}
	next.sweepsSettled(1)
	next.awaitClaim(claim.RoleImplementer, "the round ended at the restart's first reading", func(c supervise.Claim) bool { return c.UpdateRound == "" })

	next.refuseRoleThePodLacks(checkerRole)
	next.refusedFirstLaunch(checkerRole)
	next.sweepsSettled(2)
	opened := next.awaitRound(claim.RoleImplementer, podUpdateRound)
	if opened.UpdateReasons != checkerRolesDrift {
		t.Errorf("the round opened again records reasons %q, want %q read through the waiting checker", opened.UpdateReasons, checkerRolesDrift)
	}
}

// The fence of a start of the checker leaves a wait on a pod a claim of the issue records to the
// walk: here the checker's own claim, launched by the operator with no start row, waits on the
// pod (supervise.Claim.AwaitsPod) while no claim records a process in it, under a deployment with
// no idle release. The walk opens the pod's round through that claim, so the fence tells the
// controller nothing over two tries, not that the start waits until an operator acts, and marks
// no notice on the row. The control is the fence as it stood, which read a claim's process alone,
// not the pod its launch waits on, and told that the start waits until an operator acts while the
// walk opened the round.
func TestAStartsFenceLeavesAWaitOnAPodAClaimAwaitsToTheWalk(t *testing.T) {
	t.Parallel()
	rig := podBuiltBeforeChecker(t)
	rig.wantCheckerWaitsUncharged("the operator's spawn", rig.operatorSpawns())
	rig.startWaits(checkerRole, "", false)
	row := rig.startRow(checkerRole)
	for _, attempt := range []string{"first", "second"} {
		var err error
		row, err = rig.fenceTry(row, checkerRole)
		if !errors.Is(err, runtime.ErrAwaitsPodUpdate) {
			t.Fatalf("the %s try answered %v, want a wait for the pod", attempt, err)
		}
	}
	rig.wantPodWaitToldNothing("two tries of the start while the checker's claim waits on the pod")
	rig.tick()
	rig.awaitRound(checkerRole, podUpdateRound)
	rig.wantPodWaitToldNothing("the sweep that opened the round")
}

func TestARoundCapKeepsAStartWaitingWithoutACopy(t *testing.T) {
	t.Parallel()
	rig := podBuiltBeforeChecker(t, readyWorker(claim.RoleImplementer))
	rig.s.cfg.PodUpdateMaxOpenRounds = new(1)
	rig.driftingIssue("LEGION-1", "1f0e5c2a-7b3d-4e98-a6c1-0d2f9b8e3a47")
	rig.startWaits(checkerRole, checkerWaits, true)
	rig.sweepsSettled(2)
	rig.noRoundOver("while the other issue holds the one open round", claim.RoleImplementer)
	rig.wantPodWaitToldNothing("two sweeps while the limit holds the round back")
	rig.s.cfg.PodUpdateMaxOpenRounds = nil
	rig.tick()
	rig.awaitRound(claim.RoleImplementer, podUpdateRound)
}

func TestARoundCapKeepsAClaimWaitingWithoutACopy(t *testing.T) {
	t.Parallel()
	rig := podBuiltBeforeChecker(t, readyWorker(claim.RoleImplementer))
	rig.s.cfg.PodUpdateMaxOpenRounds = new(1)
	rig.driftingIssue("LEGION-1", "1f0e5c2a-7b3d-4e98-a6c1-0d2f9b8e3a47")
	rig.wantCheckerWaitsUncharged("the operator's spawn", rig.operatorSpawns())
	rig.sweepsSettled(2)
	rig.noRoundOver("while the other issue holds the one open round", claim.RoleImplementer, checkerRole)
	rig.wantPodWaitToldNothing("the sweeps while the limit holds the round back")
	rig.s.cfg.PodUpdateMaxOpenRounds = nil
	rig.tick()
	if opened := rig.awaitRound(claim.RoleImplementer, podUpdateRound); opened.UpdateReasons != checkerRolesDrift {
		t.Errorf("the round records reasons %q, want %q read through the waiting checker", opened.UpdateReasons, checkerRolesDrift)
	}
}

// The claims of the issue record two pods (groupPod answers split): the checker's launch waits on
// the pod built before the deployment defined it, while the implementer runs in the pod a
// replacement in flight built. Until the claims agree on one pod, no round opens and the start waits.
// The replacement landing ends the wait: the checker's next try,
// a minute on (startWaitsForPodRound), reads the pod the issue runs now, which runs every role,
// and launches there, charged nothing, so the claims record one pod again.
func TestAWaitWhileTheClaimsRecordTwoPodsEndsAtTheClaimsNextTry(t *testing.T) {
	t.Parallel()
	implementer := readyWorker(claim.RoleImplementer)
	implementer.pod = podUpdateReplacementPod
	rig := podBuiltBeforeChecker(t, implementer)
	rig.wantCheckerWaitsUncharged("the operator's spawn", rig.operatorSpawns())
	rig.startWaits(checkerRole, checkerWaits, true)
	rig.noRoundOver("while the claims record two pods", claim.RoleImplementer, checkerRole)
	if _, err := rig.fenceTry(rig.startRow(checkerRole), checkerRole); !errors.Is(err, runtime.ErrAwaitsPodUpdate) {
		t.Fatalf("the try of the checker's start answered %v, want a wait for the pod", err)
	}
	rig.wantPodWaitToldNothing("the sweeps and the start's try while the claims record two pods")

	rig.rt.OnSpawn, rig.rt.OnResume = nil, nil
	rig.retryLaunch()
	if c := rig.claimOf(checkerRole); c.Locator == nil || c.AwaitsPod != nil || c.Budgets.LaunchFailures != 0 {
		t.Fatalf("after its next try the checker records process %+v, waits on %+v and has %d launch failures; want it launched, waiting on nothing, uncharged",
			c.Locator, c.AwaitsPod, c.Budgets.LaunchFailures)
	}
}
