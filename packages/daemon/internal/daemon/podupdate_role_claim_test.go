package daemon

// A claim of a role the issue's pod was built without, launched with no start row: an operator's
// spawn, a resume, the boot's launch of an unfinished claim. The runtime refuses such a launch
// with a wait that names the pod (runtime.AwaitsPodUpdate, an AwaitingPodRound too), so the
// machine charges nothing, tries again every minute and keeps the pod on the claim, and the walk
// opens the pod's round through that claim over a reason of runtime.DriftRoles. And the decline
// of the pod on record, one row of the issue whoever wrote it, holds that round back only where
// its read came after the oldest wait on the pod began; where it does, the issue's architect is
// told once.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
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

// podWaitHeldNotices is each pod-wait-held notice queued for the architect of the rig's issue
// (podUpdateRig.notices, which fails on a controller notice of the kind).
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

// wantPodWaitToldOnce holds the pod-wait-held notices queued for the architect of the rig's issue
// to one, whose role is role and which names role, the issue and its pod, and answers what it
// says.
func (r *podUpdateRig) wantPodWaitToldOnce(what string, role claim.Role) string {
	r.t.Helper()
	notices := r.podWaitHeldNotices()
	if len(notices) != 1 {
		r.t.Fatalf("%s: the architect was told %d pod-wait-held notices (%+v), want one", what, len(notices), notices)
	}
	if notices[0].Role != role {
		r.t.Errorf("%s: the notice is of %q, want %q", what, notices[0].Role, role)
	}
	for _, want := range []string{string(role), podUpdateIssue, podUpdatePod} {
		if !strings.Contains(notices[0].Reason, want) {
			r.t.Errorf("%s: the notice %q does not name %q", what, notices[0].Reason, want)
		}
	}
	return notices[0].Reason
}

// wantPodWaitToldNothing holds the rig's issue to no pod-wait-held notice queued for its architect.
func (r *podUpdateRig) wantPodWaitToldNothing(what string) {
	r.t.Helper()
	if notices := r.podWaitHeldNotices(); len(notices) != 0 {
		r.t.Errorf("%s: the architect was told %+v, want nothing", what, notices)
	}
}

// A decline of the pod whose read came before a start or a claim of the checker began to wait on
// it holds no round back: nothing asked the roles to push for that wait, so the round opens at the
// first sweep, whichever writer's row stands. A decline read after the wait began holds the round
// back for as long as it stands, and the walk tells the issue's architect once, over two sweeps, of the
// checker that waits, a start as a claim, naming the pod and the work the read found. A start's
// wait is dated by its row's awaits_pod_since (startWaits), not by its row's created_at. The
// controls are the walk as it stood: it held the round back on any decline that stood, so no round
// opened; it dated a start's wait by its row's created_at, so the decline read after the start
// began to wait opened the round; and it left a start's wait to the start's own fence, so the walk
// told nothing of it.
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
				told := rig.wantPodWaitToldOnce("two sweeps while the decline stands", checkerRole)
				for _, want := range []string{"work that no branch or tag on origin holds", "starts or runs a turn"} {
					if !strings.Contains(told, want) {
						t.Errorf("the notice %q does not name %q", told, want)
					}
				}
			})
		}
	}
}

// A role waiting behind a no-reader decline gets the no-reader recovery guide, not an instruction
// to push work the daemon never found. Known work still takes priority over that procedure.
func TestAWaitingRoleBehindANoReaderDeclineGetsTheRecoveryGuide(t *testing.T) {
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
			told := rig.wantPodWaitToldOnce("two sweeps while the no-reader decline stands", checkerRole)
			if hasGuide := strings.Contains(told, noReaderRules); hasGuide == tc.knownWork {
				t.Errorf("the notice %q includes the no-reader recovery guide = %t, want %t", told, hasGuide, !tc.knownWork)
			}
		})
	}
}

// A decline of the pod read after a start on a task's own branch began to wait on it holds that
// start's round back, and the walk tells the issue's architect once, over two sweeps, of the start, as it
// tells of each start that waits on the pod (tellWaitHeld): the notice names the branch the pod
// cannot adopt, the work the read found and what ends the wait. The wait that dates the decline's
// hold (waitBegan) is the wait the notice names (waitingRoles), since both read one rule of what
// the pod lacks of a start (startPodLack). The pod has the implementer, so the start waits on its
// branch alone. The control is the decline's telling as it stood, which read what the pod lacks of
// each start without its branch while the start on the branch dated the decline's hold: the round
// was held back, and the architect was told nothing.
func TestADeclineThatHoldsBackTheRoundOfAWaitOnATaskBranchTellsItOnce(t *testing.T) {
	t.Parallel()
	const taskBranch = "legion/" + podUpdateIssue + ".b"
	branchWaits := pods.StartWaitsForPodPrefix + "implementer of " + podUpdateIssue + " on " + taskBranch + ", in the pod " + podUpdatePod + ": " + runtime.ErrAwaitsPodUpdate.Error()
	rig := newPodUpdateRigWith(t, podUpdateRigOptions{pod: podFacts{lacksTaskBranch: podUpdatePod}}, readyWorker(claim.RoleImplementer))
	rig.startWaitsOnBranch(claim.RoleImplementer, taskBranch, branchWaits, true)
	rig.clock.advance(time.Minute)
	declineWriters[0].write(rig, rig.clock.Now())
	rig.sweepsSettled(2)
	rig.noRoundOver("while a decline read after the wait on the task branch began stands", claim.RoleImplementer)
	told := rig.wantPodWaitToldOnce("two sweeps while the decline stands", claim.RoleImplementer)
	for _, want := range []string{"was made before it could run the task branch " + taskBranch + ".", "work that no branch or tag on origin holds", "starts or runs a turn"} {
		if !strings.Contains(told, want) {
			t.Errorf("the notice %q does not say %q", told, want)
		}
	}
	if strings.Contains(told, "before the deployment defined") {
		t.Errorf("the notice %q says the pod lacks the implementer, a role it was built with", told)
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

// fenceTry is a try of row, a start of role on the rig's issue, at the fence of a start that waits
// on its pod (the outbox's roleWaitsForItsPod) under a deployment whose idle release runs or does
// not, and the retry the outbox records of it (startTried, which sets awaits_pod_since when the try
// ended in runtime.ErrAwaitsPodUpdate). It answers the try's error, and the row as the try leaves
// it. The start runs in role's own slot, as a start that names no claim does (fenceTryIn).
func (r *podUpdateRig) fenceTry(row record.OutboxRow, role claim.Role, idleReleases bool) (record.OutboxRow, error) {
	r.t.Helper()
	return r.fenceTryIn(row, claim.Agent(role), role, idleReleases)
}

// fenceTryIn is fenceTry for a start that runs in slot, the slot of the claim it names
// (claim.ResolveSlot), which the fence judges with the start's role (runtime.OtherSlot,
// runtime.JudgedRole): a keyed agent's start of one role in another role's slot reads the plan.
func (r *podUpdateRig) fenceTryIn(row record.OutboxRow, slot claim.Agent, role claim.Role, idleReleases bool) (record.OutboxRow, error) {
	r.t.Helper()
	lane := &outbox{log: quietLogger(), pool: r.pool, dispatchProject: "LEGION", records: r.records, supervisor: r.sup,
		project: podUpdateProject, idleReleases: idleReleases, now: r.clock.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: r.clock.Now}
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
// (store.PausePodHold.RolesOnly), and the pod lacks it, so the walk and the start's fence read the
// hold as unused (podHolds.lacked): it holds nothing, the round and the idle release each read
// every head of the disk before they take the pod, and over the two sweeps after the resume, with
// the start waiting at its fence, nobody is told of a hold. Where the pause also owes a launch to
// the implementer, a role the pod has, the hold holds the pod until that role is ready in it, and
// the walk tells the issue's architect once, over the two sweeps, that the checker waits on the pod the
// hold keeps, though no claim records the pod: it reads the pod by the issue (IssuePod). So it
// does where the start's fence would tell of the wait too, under no idle release or with a decline
// of the pod standing: the hold makes the pod the walk's (walkOwnsPod), so the fence tells nothing,
// and the one notice is the walk's. The controls are the walk as it stood, which told nothing of a
// pod no claim records, and the fence as it stood, which read the walk's ownership from groupPod
// alone and told the wait as one nothing but an operator ends, or as the decline's, beside the
// walk's notice.
func TestAPauseHoldOfAPodWhoseOnlyOwedLaunchesAreRolesItLacksHoldsNothingAfterTheResume(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name            string
		implementerOwed bool
		noIdleRelease   bool
		declined        bool
	}{
		{name: "the checker is the one launch owed"},
		{name: "the implementer is owed a launch too", implementerOwed: true},
		{name: "the implementer is owed a launch too, under no idle release", implementerOwed: true, noIdleRelease: true},
		{name: "the implementer is owed a launch too, with a decline of the pod standing", implementerOwed: true, declined: true},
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

			if tc.declined {
				declineWriters[0].write(rig, rig.clock.Now())
			}
			if _, err := rig.fenceTry(rig.startRow(checkerRole), checkerRole, !tc.noIdleRelease); !errors.Is(err, runtime.ErrAwaitsPodUpdate) {
				t.Fatalf("the try of the checker's pause-wake start answered %v, want a wait for the pod", err)
			}
			rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
			rig.sweepsSettled(2)
			end := podHoldEnd(t, rig.pool, podUpdateIssue)
			if !tc.implementerOwed {
				rig.wantPodWaitToldNothing("two sweeps after the resume, while the hold that only the checker, a role the pod lacks, needs holds nothing")
				return
			}
			if end != "" {
				t.Fatalf("after the resume the pod's hold ended as %q, want it standing until the implementer is ready", end)
			}
			told := rig.wantPodWaitToldOnce("two sweeps while the hold of the ended pause stands", checkerRole)
			if want := podWaitPauseHeldWords(podUpdateIssue, podUpdatePod, checkerRoleWaits()); told != want {
				t.Errorf("the one notice reads %q, want the walk's notice of the pause's hold, %q", told, want)
			}
		})
	}
}

// A start of the checker waits on a pod that an ended pause's hold keeps, on an issue whose claims
// are all retired: podUpdateGroups leaves retired claims out, so the issue has no group. The pause
// held the start, which is still queued (outbox.held_by_pause), so the pod is still needed (the
// store's unusedPausePod) and the hold still holds it (podHolds.held), for the walk and for the
// start's fence alike: walkOwnsPod answers walkOwnsHeldPod and the start's fence tells nothing
// (podlessWaitNotice); and the walk visits the issue too so tellPodlessPauseHeldWait tells the
// controller once, over two sweeps, though no live claim stands on the issue. The controls are the
// walk visiting only the issues that have a group of claims, and the walk reading every standing
// hold as unused (roundClock.held answering false); each tells that wait nothing.
// TestAStartWaitingOnAnUnusedHeldPodWithOnlyRetiredClaimsIsToldByItsFence is the same issue with
// nothing that needs the pod.
func TestAStartWaitingOnAHeldPodWithOnlyRetiredClaimsIsToldOnce(t *testing.T) {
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
	if _, err := rig.fenceTry(rig.startRow(checkerRole), checkerRole, true); !errors.Is(err, runtime.ErrAwaitsPodUpdate) ||
		strings.HasPrefix(err.Error(), startWaitToldPrefix) {
		t.Fatalf("the try of the checker's start answered %v, want a wait for the pod that tells nobody", err)
	}
	rig.wantPodWaitToldNothing("the start's fence while a pause's hold keeps the pod")

	rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
	rig.sweepsSettled(2)
	told := rig.wantPodWaitToldOnce("two sweeps while the hold of the ended pause stands", checkerRole)
	if want := podWaitPauseHeldWords(podUpdateIssue, podUpdatePod, checkerRoleWaits()); told != want {
		t.Errorf("the one notice reads %q, want the walk's notice of the pause's hold, %q", told, want)
	}
}

// checkerRoleWaits is the one wait of the checker, in its own slot, on the rig's pod, which was
// built before the deployment defined the checker: what a pod-wait-held notice names of it.
func checkerRoleWaits() []podWaiter {
	return []podWaiter{{role: checkerRole, slot: claim.Agent(checkerRole), lack: startLack{PodLack: runtime.PodLack{Role: true}}}}
}

// A start of the checker waits on a pod whose hold an ended pause left standing, on an issue whose
// claims are all retired, and nothing needs the pod any more: no pause stands, no claim may run, no
// row a pause held is queued and no pause owes a launch (the store's unusedPausePod). The hold
// holds nothing (podHolds.held), for the walk and for the start's fence alike, so the walk owns no
// pod (walkOwnsNoPod): it does not visit the issue and tells nothing, and the fence's own rules
// tell the wait, once over two tries and two sweeps. Under no idle release the fence tells that
// the start waits until an operator acts (podWaitWithNoReleaseWords); with the release on and a
// decline of the pod standing it tells what the decline found (podWaitDeclinedWords); with the
// release on and no decline it tells nothing, since the release of a pod no claim holds ends the
// wait. This rig runs no idle release: the release is the fence's setting at each try
// (outbox.idleReleases, fenceTry), so each case sets it, and the walk reads none of it. The control
// is the fence reading every standing hold as held (podlessWaitNotice passing stands to
// walkOwnsPod, the code before this fix), which tells nobody under no idle release or behind the
// decline.
func TestAStartWaitingOnAnUnusedHeldPodWithOnlyRetiredClaimsIsToldByItsFence(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		idleReleases bool
		declined     bool
	}{
		{name: "under no idle release"},
		{name: "with the idle release on and a decline of the pod standing", idleReleases: true, declined: true},
		{name: "with the idle release on", idleReleases: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := podBuiltBeforeChecker(t, podUpdateRole{role: claim.RoleImplementer, state: supervise.StateRetired})
			held := openLegionPause(t, rig.pool, rig.clock.Now())
			holdLegionPod(t, rig.st, held, podUpdateIssue, rig.clock.Now())
			rig.clock.advance(time.Minute)
			ended := rig.clock.Now()
			endLegionPause(t, rig.pool, held, ended)
			if tc.declined {
				declineWriters[0].write(rig, ended)
			}
			if hold, stands, err := rig.st.PausePodHoldOf(rig.ctx, "LEGION", podUpdateIssue); err != nil || !stands || !hold.UnusedSince.Equal(ended) {
				t.Fatalf("the pod's hold = %+v, %t, %v; want it standing over a pod unused since the pause's end %s", hold, stands, err, ended)
			}

			rig.startWaits(checkerRole, "", false)
			row := rig.startRow(checkerRole)
			for _, attempt := range []string{"first", "second"} {
				var err error
				row, err = rig.fenceTry(row, checkerRole, tc.idleReleases)
				if !errors.Is(err, runtime.ErrAwaitsPodUpdate) {
					t.Fatalf("the %s try of the checker's start answered %v, want a wait for the pod", attempt, err)
				}
				if told := strings.HasPrefix(err.Error(), startWaitToldPrefix); told == (tc.idleReleases && !tc.declined) {
					t.Fatalf("the %s try answered %v, a wait whose text marks the architect told = %t, want %t", attempt, err, told, !told)
				}
			}
			rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
			rig.sweepsSettled(2)

			if tc.idleReleases && !tc.declined {
				rig.wantPodWaitToldNothing("two tries and two sweeps where the idle release of the pod ends the wait")
				return
			}
			made := podMade(runtime.PodLack{Role: true}, claim.Agent(checkerRole), checkerRole)
			want := podWaitWithNoReleaseWords(podUpdateIssue, podUpdatePod, checkerRole, made)
			if tc.declined {
				declined, err := rig.st.IdleDeclineOf(rig.ctx, podUpdateProject, podUpdateIssue)
				if err != nil {
					t.Fatalf("read the decline of the pod: %v", err)
				}
				want = podWaitDeclinedWords(podUpdateIssue, podUpdatePod, checkerRole, made, declinedHold(declined))
			}
			if told := rig.wantPodWaitToldOnce("two tries and two sweeps over a pod nothing needs", checkerRole); told != want {
				t.Errorf("the one notice reads %q, want the fence's, %q", told, want)
			}
		})
	}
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
		row, err = rig.fenceTry(row, checkerRole, false)
		if !errors.Is(err, runtime.ErrAwaitsPodUpdate) || strings.HasPrefix(err.Error(), startWaitToldPrefix) {
			t.Fatalf("the %s try answered %v, want a wait for the pod that tells nobody", attempt, err)
		}
	}
	rig.wantPodWaitToldNothing("two tries of the start while the checker's claim waits on the pod")
	rig.tick()
	rig.awaitRound(checkerRole, podUpdateRound)
	rig.wantPodWaitToldNothing("the sweep that opened the round")
}

// A limit of the project on its update rounds holds back the round a start of the checker waits
// on: pod_update_max_open_rounds lets one round open, and another issue, which sorts first, holds
// it. The walk tells the issue's architect once, over two sweeps, that the checker waits on the pod and
// which limit holds the round back; once the limit lets it, the round opens. The control is the
// walk as it stood, which only logged the issues the limits held back.
func TestALimitThatHoldsBackTheRoundAStartWaitsOnIsToldOnce(t *testing.T) {
	t.Parallel()
	rig := podBuiltBeforeChecker(t, readyWorker(claim.RoleImplementer))
	rig.s.cfg.PodUpdateMaxOpenRounds = new(1)
	rig.driftingIssue("LEGION-1", "1f0e5c2a-7b3d-4e98-a6c1-0d2f9b8e3a47")
	rig.startWaits(checkerRole, checkerWaits, true)
	rig.sweepsSettled(2)
	rig.noRoundOver("while the other issue holds the one open round", claim.RoleImplementer)
	if told := rig.wantPodWaitToldOnce("two sweeps while the limit holds the round back", checkerRole); !strings.Contains(told, "pod_update_max_open_rounds (1)") {
		t.Errorf("the notice %q does not name the limit that holds the round back", told)
	}
	rig.s.cfg.PodUpdateMaxOpenRounds = nil
	rig.tick()
	rig.awaitRound(claim.RoleImplementer, podUpdateRound)
}

// A limit of the project on its update rounds holds back the round a claim of the checker waits
// on: the operator's spawn of the checker, a launch with no start row, is refused with a wait
// that names the pod built before the deployment defined it (supervise.Claim.AwaitsPod), while
// pod_update_max_open_rounds lets one round open and another issue, which sorts first, holds it.
// The walk tells the issue's architect once, over two sweeps and the sweeps after them, that the checker
// waits on the pod and which limit holds the round back, as it tells of a start that waits
// (TestALimitThatHoldsBackTheRoundAStartWaitsOnIsToldOnce); once the limit lets it, the round
// opens through that claim over the reason the runtime reads of the pod for the checker. The
// control is the telling of the waiting starts alone (tellLimitHeldWait passing over the claims
// that wait), which told nothing of the claim.
func TestALimitThatHoldsBackTheRoundAClaimWaitsOnIsToldOnce(t *testing.T) {
	t.Parallel()
	rig := podBuiltBeforeChecker(t, readyWorker(claim.RoleImplementer))
	rig.s.cfg.PodUpdateMaxOpenRounds = new(1)
	rig.driftingIssue("LEGION-1", "1f0e5c2a-7b3d-4e98-a6c1-0d2f9b8e3a47")
	rig.wantCheckerWaitsUncharged("the operator's spawn", rig.operatorSpawns())
	rig.sweepsSettled(2)
	rig.noRoundOver("while the other issue holds the one open round", claim.RoleImplementer, checkerRole)
	if told := rig.wantPodWaitToldOnce("the sweeps while the limit holds the round back", checkerRole); !strings.Contains(told, "pod_update_max_open_rounds (1)") {
		t.Errorf("the notice %q does not name the limit that holds the round back", told)
	}
	rig.s.cfg.PodUpdateMaxOpenRounds = nil
	rig.tick()
	if opened := rig.awaitRound(claim.RoleImplementer, podUpdateRound); opened.UpdateReasons != checkerRolesDrift {
		t.Errorf("the round records reasons %q, want %q read through the waiting checker", opened.UpdateReasons, checkerRolesDrift)
	}
}

// A limit of the project on its update rounds holds back the round over a pod that a claim of
// the implementer, a role the pod was built with, waits on for another cause: under
// dispatch_token_broker with no transition file, its relaunch into a pod built before the exchange
// identity is refused (runtime.AwaitingPodRound), so it records no process and its launch waits on
// the pod (supervise.Claim.AwaitsPod), while pod_update_max_open_rounds lets one round open and
// another issue, which sorts first, holds it. Every pod-wait-held notice says what the pod was made
// without or before of each wait it names (podMadeList), and the runtime reads the pod as built with
// the implementer (startPodLack), so over the sweeps the walk names the implementer in no notice
// (waitingRoles): alone it tells nothing, and beside the operator's spawn of the checker, a role
// the pod was built without, whose claim waits on the same pod, it tells once of the checker
// alone, which shows the walk still tells over that limit. The sweeps whose asks noRoundOver
// counts come after the other issue's claim records its round, so the ask of that round is queued
// before them. The control is waitingRoles taking every role of a claim that waits on the pod
// (awaitingPodClaims with no startPodLack), which names the implementer in a notice in both rows.
func TestALimitHeldClaimThatWaitsOnThePodForAnotherCauseIsToldNothingOfIt(t *testing.T) {
	t.Parallel()
	const otherIssue, otherPod = "LEGION-1", "1f0e5c2a-7b3d-4e98-a6c1-0d2f9b8e3a47"
	for _, tc := range []struct {
		name string
		// checker adds the operator's spawn of the checker, whose claim waits on the pod for the
		// role the pod lacks, and is the one role the architect is told of.
		checker bool
	}{
		{name: "the implementer alone"},
		{name: "beside a claim of a role the pod lacks", checker: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := podBuiltBeforeChecker(t, readyWorker(claim.RoleImplementer))
			rig.s.cfg.PodUpdateMaxOpenRounds = new(1)
			other := rig.driftingIssue(otherIssue, otherPod)
			rig.drifts(podUpdateExchangeDrift)
			rig.refuseUntilReplaced(claim.RoleImplementer)
			rig.diesRefused(claim.RoleImplementer)
			waiting := []claim.Role{claim.RoleImplementer}
			if tc.checker {
				rig.wantCheckerWaitsUncharged("the operator's spawn", rig.operatorSpawns())
				waiting = append(waiting, checkerRole)
			}
			rig.sweepsSettled(1)
			testwait.Eventually(t, otherIssue+" to record the one open round", func() bool {
				return rig.machineClaim(other).UpdateRound == supervise.PodRound(otherPod)
			})
			rig.sweepsSettled(2)
			rig.noRoundOver("while the other issue holds the one open round", waiting...)
			if !tc.checker {
				rig.wantPodWaitToldNothing("the sweeps while the limit holds back the round the implementer waits on")
				return
			}
			told := rig.wantPodWaitToldOnce("the sweeps while the limit holds the round back", checkerRole)
			if strings.Contains(told, string(claim.RoleImplementer)) {
				t.Errorf("the notice %q names the implementer, a role the pod was built with", told)
			}
		})
	}
}

// The mark of a limit's telling is dated by the telling, and a later wait held back by the same
// limit on the same pod is told again once the mark is older than that wait: the mark stands for
// a wait by the rule a decline holds a wait's round back by, only where the oldest wait on the pod
// began at or before it (pods.IdleDecline.CheckedSince). pod_update_max_open_rounds holds back
// the round the checker's start waits on, and the issue's architect is told once over two sweeps. The
// start's next try fails for another cause, which ends the wait, and a sweep reads it so. A minute
// on, the start waits on the pod again, under the same limit: two sweeps tell the architect of
// that wait once more, and of the same role. The control is the mark as it stood, with no date,
// which told the later wait nothing, since the mark already named the checker.
func TestALaterWaitTheSameLimitHoldsBackIsToldAgain(t *testing.T) {
	t.Parallel()
	rig := podBuiltBeforeChecker(t, readyWorker(claim.RoleImplementer))
	rig.s.cfg.PodUpdateMaxOpenRounds = new(1)
	rig.driftingIssue("LEGION-1", "1f0e5c2a-7b3d-4e98-a6c1-0d2f9b8e3a47")
	row := rig.startWaits(checkerRole, checkerWaits, true)
	rig.sweepsSettled(2)
	rig.wantPodWaitToldOnce("two sweeps while the limit holds the round back", checkerRole)

	rig.startTried(row, "Dispatch is down", false)
	rig.sweepsSettled(1)
	rig.clock.advance(time.Minute)
	rig.startTried(row, checkerWaits, true)
	rig.sweepsSettled(2)
	rig.noRoundOver("while the other issue still holds the one open round", claim.RoleImplementer)
	notices := rig.podWaitHeldNotices()
	if len(notices) != 2 {
		t.Fatalf("the architect was told %d pod-wait-held notices (%+v), want two: one of each wait the limit held back", len(notices), notices)
	}
	for i, notice := range notices {
		if notice.Role != checkerRole || !strings.Contains(notice.Reason, "pod_update_max_open_rounds (1)") {
			t.Errorf("notice %d is of %q and reads %q, want the checker's, naming the limit that holds the round back", i+1, notice.Role, notice.Reason)
		}
	}
}

// Under a round limit, a start of a second role waits on the pod first and is told at t1; later a
// claim of the checker begins waiting on the same pod and is told under the same mark, which dates
// the mark again at that telling (tellWaitOnce). When the start's wait ends, the next sweep's
// since is the checker's beginning (waitBegan), which is at or before the mark's new date, so the
// mark still stands and the checker is not told a second time. The control is the mark keeping the
// date of its first telling when it adds a later role, so the sweep after the start's wait ends
// tells the checker a second time.
func TestALaterClaimsWaitAddedToALimitsToldMarkIsNotToldAgain(t *testing.T) {
	t.Parallel()
	const criticRole = claim.Role("critic")
	criticWaits := pods.StartWaitsForPodPrefix + "critic of " + podUpdateIssue + ": the pod " + podUpdatePod +
		" was built before the deployment defined critic; its update round or its release replaces it"
	rig := newPodUpdateRigWith(t, podUpdateRigOptions{
		pod: podFacts{lacks: map[claim.Role]string{checkerRole: podUpdatePod, criticRole: podUpdatePod}},
	}, readyWorker(claim.RoleImplementer))
	rig.s.cfg.PodUpdateMaxOpenRounds = new(1)
	rig.driftingIssue("LEGION-1", "1f0e5c2a-7b3d-4e98-a6c1-0d2f9b8e3a47")

	criticRow := rig.startWaits(criticRole, criticWaits, true)
	rig.sweepsSettled(2)
	rig.wantPodWaitToldOnce("two sweeps while only the critic's start waits", criticRole)

	rig.clock.advance(time.Minute)
	rig.wantCheckerWaitsUncharged("the operator's spawn", rig.operatorSpawns())
	rig.clock.advance(time.Minute)
	rig.sweepsSettled(2)
	if notices := rig.podWaitHeldNotices(); len(notices) != 2 || notices[1].Role != checkerRole {
		t.Fatalf("after the checker's claim began waiting the architect was told %+v, want two notices, the second of the checker", notices)
	}

	rig.startTried(criticRow, "Dispatch is down", false)
	rig.sweepsSettled(2)
	rig.noRoundOver("while the other issue still holds the one open round", claim.RoleImplementer, checkerRole)
	notices := rig.podWaitHeldNotices()
	if len(notices) != 2 {
		t.Fatalf("after the critic's wait ended the architect was told %d pod-wait-held notices (%+v), want two: the checker's wait never ended", len(notices), notices)
	}
	for i, want := range []claim.Role{criticRole, checkerRole} {
		if notices[i].Role != want || !strings.Contains(notices[i].Reason, "pod_update_max_open_rounds (1)") {
			t.Errorf("notice %d is of %q and reads %q, want %q naming the limit that holds the round back", i+1, notices[i].Role, notices[i].Reason, want)
		}
	}
}

// A limit of the project on its update rounds holds back the round a start on a task's own branch
// waits on, and the walk tells the issue's architect of it, and of a later wait of its role and slot on
// the issue's own branch. The limit's mark is dated by the oldest wait it holds back (waitBegan),
// and each such wait is one its notices name (waitingRoles), by its role, slot and branch
// (podWaitKey), since both read one rule of what the pod lacks of a start (startPodLack). The
// checker, a role the pod was built without, starts on the task branch, which the pod cannot adopt
// either, while pod_update_max_open_rounds lets one round open and another issue, which sorts
// first, holds it: two sweeps tell the architect once that the pod was made before the deployment
// defined the checker and before it could run that branch. A minute on, a start of the checker on
// the issue's own branch waits too. The mark of the first telling still stands, since the start on
// the task branch it named still waits, and it names no wait of the later start, so two sweeps tell
// the controller of the later start once. The control is the limit's telling as it stood, which
// read what the pod lacks of each start without its branch while the start on the branch dated the
// mark: the first notice named no branch, and the later start, of the role and slot the mark
// already named, was never told.
func TestALimitTellsAWaitOnATaskBranchAndALaterWaitOfItsRole(t *testing.T) {
	t.Parallel()
	const taskBranch = "legion/" + podUpdateIssue + ".b"
	branchWaits := pods.StartWaitsForPodPrefix + "checker of " + podUpdateIssue + " on " + taskBranch + ", in the pod " + podUpdatePod + ": " + runtime.ErrAwaitsPodUpdate.Error()
	rig := newPodUpdateRigWith(t, podUpdateRigOptions{
		pod: podFacts{lacks: map[claim.Role]string{checkerRole: podUpdatePod}, lacksTaskBranch: podUpdatePod},
	}, readyWorker(claim.RoleImplementer))
	rig.s.cfg.PodUpdateMaxOpenRounds = new(1)
	rig.driftingIssue("LEGION-1", "1f0e5c2a-7b3d-4e98-a6c1-0d2f9b8e3a47")

	rig.startWaitsOnBranch(checkerRole, taskBranch, branchWaits, true)
	rig.sweepsSettled(2)
	rig.noRoundOver("while the other issue holds the one open round", claim.RoleImplementer)
	told := rig.wantPodWaitToldOnce("two sweeps while the limit holds back the round the start on the task branch waits on", checkerRole)
	if want := "was made before the deployment defined checker, and before it could run the task branch " + taskBranch + ". Only the update round of the pod ends this wait."; !strings.Contains(told, want) {
		t.Errorf("the notice %q does not say %q", told, want)
	}

	rig.clock.advance(time.Minute)
	rig.startWaits(checkerRole, checkerWaits, true)
	rig.sweepsSettled(2)
	rig.noRoundOver("while the other issue still holds the one open round", claim.RoleImplementer)
	notices := rig.podWaitHeldNotices()
	if len(notices) != 2 {
		t.Fatalf("after the later start began waiting the architect was told %d pod-wait-held notices (%+v), want two: the start on the task branch and the later start", len(notices), notices)
	}
	later := notices[1]
	if later.Role != checkerRole || !strings.Contains(later.Reason, "was made before the deployment defined checker. Only the update round of the pod ends this wait.") ||
		!strings.Contains(later.Reason, "pod_update_max_open_rounds (1)") || strings.Contains(later.Reason, taskBranch) {
		t.Errorf("the second notice is of %q and reads %q, want the checker's later start on the issue's own branch, under the limit", later.Role, later.Reason)
	}
}

// The walk marks the roles of a pod-wait-held notice told only once the store has written it:
// where the workflow's enqueue writes nothing, as it writes nothing for an issue of another
// project, the next sweep tells again, and once the notice is written, no later sweep tells it a
// second time. The control is the mark as it stood, made whether or not the notice was written,
// so the wait was never told.
func TestAWaitIsMarkedToldOnlyOnceItsNoticeIsWritten(t *testing.T) {
	t.Parallel()
	rig := podBuiltBeforeChecker(t, readyWorker(claim.RoleImplementer))
	rig.wantCheckerWaitsUncharged("the operator's spawn", rig.operatorSpawns())
	rig.clock.advance(time.Minute)
	declineWriters[0].write(rig, rig.clock.Now())
	enqueue := rig.s.plan.enqueue
	var refused atomic.Bool
	rig.s.plan.enqueue = func(ctx context.Context, issue string, payloads ...record.OutboxPayload) (bool, error) {
		if notice, ok := payloads[0].(record.Notice); ok && notice.Kind == record.PodWaitHeldNotice && !refused.Swap(true) {
			return false, nil
		}
		return enqueue(ctx, issue, payloads...)
	}
	rig.sweepsSettled(1)
	rig.wantPodWaitToldNothing("a sweep whose notice the store wrote nothing of")
	rig.clock.advance(time.Minute)
	rig.sweepsSettled(2)
	rig.wantPodWaitToldOnce("the two sweeps after it", checkerRole)
}

// A pod-wait-held notice says what the pod was made without of each wait it names (podMadeList),
// as the fence of one start says it (podMade): a start of a second agent of the implementer waits
// on its slot, `implementer-2`, which the pod was built without, though the pod has the
// implementer, the role of the start's step; a start of the checker waits on a role the deployment
// defined after the pod was built; and the two wait together. Behind a standing decline
// (tellWaitHeld), the hold of an ended pause (tellPauseHeldWait) and pod_update_max_open_rounds
// (tellLimitHeldWait) alike, the walk tells the issue's architect once, over two sweeps, that the pod was
// made without the slot, before the deployment defined the role, or both. The control is the
// notice as it stood, which said of every wait that the pod was made before the deployment defined
// its role, the implementer too.
func TestAPodWaitNoticeNamesWhetherThePodLacksARoleOrASlot(t *testing.T) {
	t.Parallel()
	second := agentClaimToken(t, podUpdateIssue, "implementer-2")
	slotWaits := func(r *podUpdateRig) int64 {
		return r.startWaitsClaim(claim.RoleImplementer, second, implementerWaits, true)
	}
	checkerStartWaits := func(r *podUpdateRig) int64 { return r.startWaits(checkerRole, checkerWaits, true) }
	const slotMade = "was made without implementer-2, the slot of the claim's agent"
	waits := []struct {
		name  string
		lacks map[claim.Role]string
		// starts queue the starts that wait, in this order, and answer their rows. role is the
		// role of the first, which the notice is of.
		starts []func(*podUpdateRig) int64
		role   claim.Role
		// want is what the notice says of how the pod was made, and refused what it may not say.
		want, refused string
	}{
		{name: "a slot the pod lacks", lacks: map[claim.Role]string{"implementer-2": podUpdatePod},
			starts: []func(*podUpdateRig) int64{slotWaits}, role: claim.RoleImplementer,
			want: slotMade, refused: "before the deployment defined"},
		{name: "a role the pod lacks", lacks: map[claim.Role]string{checkerRole: podUpdatePod},
			starts: []func(*podUpdateRig) int64{checkerStartWaits}, role: checkerRole,
			want: "was made before the deployment defined checker", refused: "the slot of the claim's agent"},
		{name: "a slot and a role the pod lacks", lacks: map[claim.Role]string{"implementer-2": podUpdatePod, checkerRole: podUpdatePod},
			starts: []func(*podUpdateRig) int64{slotWaits, checkerStartWaits}, role: claim.RoleImplementer,
			want: slotMade + ", and before the deployment defined checker"},
	}
	holders := []struct {
		name string
		// member is the rig's one claim, of the implementer.
		member podUpdateRole
		// hold makes the holder hold back the round that the starts that wait open: wait queues
		// them and answers their rows.
		hold func(r *podUpdateRig, wait func() []int64)
	}{
		{name: "a standing decline", member: readyWorker(claim.RoleImplementer), hold: func(r *podUpdateRig, wait func() []int64) {
			wait()
			r.clock.advance(time.Minute)
			declineWriters[0].write(r, r.clock.Now())
		}},
		{name: "the hold of an ended pause", member: podUpdateRole{role: claim.RoleImplementer, state: supervise.StateRetired},
			hold: func(r *podUpdateRig, wait func() []int64) {
				held := openLegionPause(r.t, r.pool, r.clock.Now())
				holdLegionPod(r.t, r.st, held, podUpdateIssue, r.clock.Now())
				r.clock.advance(time.Minute)
				endLegionPause(r.t, r.pool, held, r.clock.Now())
				// The pause held each start, and the resume marked it so (record.Postgres.MarkPauseHeldRows):
				// the row is still queued, so the hold still holds the pod.
				for _, row := range wait() {
					if _, err := r.pool.Exec(r.ctx, `update outbox set held_by_pause = $2 where id = $1`, row, held); err != nil {
						r.t.Fatalf("mark the start row %d held by pause %d: %v", row, held, err)
					}
				}
				r.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
			}},
		{name: "pod_update_max_open_rounds", member: readyWorker(claim.RoleImplementer), hold: func(r *podUpdateRig, wait func() []int64) {
			r.s.cfg.PodUpdateMaxOpenRounds = new(1)
			r.driftingIssue("LEGION-1", "1f0e5c2a-7b3d-4e98-a6c1-0d2f9b8e3a47")
			wait()
		}},
	}
	for _, holder := range holders {
		for _, w := range waits {
			t.Run(w.name+" behind "+holder.name, func(t *testing.T) {
				t.Parallel()
				rig := newPodUpdateRigWith(t, podUpdateRigOptions{pod: podFacts{lacks: w.lacks}}, holder.member)
				holder.hold(rig, func() []int64 {
					rows := make([]int64, 0, len(w.starts))
					for _, start := range w.starts {
						rows = append(rows, start(rig))
					}
					return rows
				})
				rig.sweepsSettled(2)
				told := rig.wantPodWaitToldOnce("two sweeps while "+holder.name+" holds the round back", w.role)
				if !strings.Contains(told, w.want) {
					t.Errorf("the notice %q does not say %q", told, w.want)
				}
				if w.refused != "" && strings.Contains(told, w.refused) {
					t.Errorf("the notice %q says %q", told, w.refused)
				}
			})
		}
	}
}

// The claims of the issue record two pods (groupPod answers split): the checker's launch waits on
// the pod built before the deployment defined it, while the implementer runs in the pod a
// replacement in flight built. The walk decides nothing of such an issue (reconcileIssuePodUpdate
// logs the split and returns) and the start's fence tells nothing (podlessWaitNotice), since
// neither can say which pod the issue keeps: over two sweeps and a try of the checker's start, no
// round opens and nobody is told. The replacement landing ends the wait: the checker's next try,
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
	if _, err := rig.fenceTry(rig.startRow(checkerRole), checkerRole, true); !errors.Is(err, runtime.ErrAwaitsPodUpdate) ||
		strings.HasPrefix(err.Error(), startWaitToldPrefix) {
		t.Fatalf("the try of the checker's start answered %v, want a wait for the pod that tells nobody", err)
	}
	rig.wantPodWaitToldNothing("the sweeps and the start's try while the claims record two pods")

	rig.rt.OnSpawn, rig.rt.OnResume = nil, nil
	rig.retryLaunch()
	if c := rig.claimOf(checkerRole); c.Locator == nil || c.AwaitsPod != nil || c.Budgets.LaunchFailures != 0 {
		t.Fatalf("after its next try the checker records process %+v, waits on %+v and has %d launch failures; want it launched, waiting on nothing, uncharged",
			c.Locator, c.AwaitsPod, c.Budgets.LaunchFailures)
	}
}

// replacedPodRuntime is the fake runtime whose issue pod is replaced after the first read of what
// it lacks: that read answers that podUpdatePod was built without the checker, and every later one
// that the live pod is podUpdateReplacementPod, which lacks nothing. reads counts the reads.
type replacedPodRuntime struct {
	*fake.Runtime
	reads int
}

func (r *replacedPodRuntime) PodLacks(_ string, _ claim.Agent, role claim.Role) (string, runtime.PodLack) {
	r.reads++
	if r.reads == 1 && role == checkerRole {
		return podUpdatePod, runtime.PodLack{Role: true}
	}
	return podUpdateReplacementPod, runtime.PodLack{}
}

// The walk names a claim whose launch waits on the pod (waitingRoles) with what the pod lacked of
// it at the one read that took the claim (awaitingPodClaims): where the pod is replaced after that
// read, as a launch can replace it mid-sweep, the checker's claim is still named by the role the
// pod was built without, and the notice's words say so, never naming no cause. The control is
// waitingRoles reading what the pod lacks of the claim a second time, which the replaced pod
// answers with nothing: the claim is named with no lack, and the pod is read of it twice.
func TestWaitingRolesKeepsTheLackReadWhenThePodChangesMidSweep(t *testing.T) {
	t.Parallel()
	rt := &replacedPodRuntime{Runtime: fake.NewRuntime()}
	s := &supervision{runtime: rt, log: quietLogger()}
	checker := waitingOn(t, checkerRole, podUpdatePod, "", true)
	waiters := s.waitingRoles(podUpdateIssue, podUpdatePod, []supervise.Claim{checker}, nil, podPlanRoles{}, nil)
	want := []podWaiter{{role: checkerRole, slot: claim.Agent(checkerRole), lack: startLack{PodLack: runtime.PodLack{Role: true}}}}
	if !slices.Equal(waiters, want) {
		t.Errorf("waitingRoles = %+v, want %+v: the checker's claim, with the role the read that took it found the pod lacks", waiters, want)
	}
	if made, wantMade := podMadeList(waiters), "before the deployment defined checker"; made != wantMade {
		t.Errorf("podMadeList = %q, want %q", made, wantMade)
	}
	if rt.reads != 1 {
		t.Errorf("the runtime read what the pod lacks of the checker's claim %d times, want once", rt.reads)
	}
}

// A wait in a slot of another name than its role that a reading of the plan judged without asking
// about that role (the zero podPlanRoles: awaitingPodClaims for a claim, unownedPodWaiters for a
// start the idle release names) is judged by the role of its step, so a role of the plan, prober,
// whose keyed agent runs in the implementer's slot, is a role the pod was built without. Its notice
// says the pod was made without a slot, a role or a task branch the start needs, never that it was
// made before the deployment defined prober, which the deployment never defines; the wait is still
// taken, with the lack that took it. The controls keep their words: the checker's claim and the
// checker's start in the checker's own slot, which every reading judges by its role, and a start
// of the checker in the implementer's slot that the walk's reading asked the plan about and found
// no role of it, each say the pod was made before the deployment defined the checker.
func TestAPodWaitNoticeSaysNoDeploymentDefinedARoleItsReadingDidNotAsk(t *testing.T) {
	t.Parallel()
	const prober claim.Role = "prober"
	const unasked = "without a slot, a role or a task branch this start needs"
	const deployment = "before the deployment defined checker"
	implementer := claim.Agent(claim.RoleImplementer)
	rt := podRolesRuntime{Runtime: fake.NewRuntime(), podFacts: podFacts{lacks: map[claim.Role]string{prober: podUpdatePod, checkerRole: podUpdatePod}}}
	s := &supervision{runtime: rt, log: quietLogger()}
	keyedClaim := func(t *testing.T, role claim.Role) supervise.Claim {
		token := agentClaimToken(t, podUpdateIssue, implementer)
		awaited := awaitedLocator(token, podUpdatePod, waitingGeneration)
		return supervise.Claim{Token: token, Issue: podUpdateIssue, Role: role, State: supervise.StateLaunching, AwaitsPod: &awaited}
	}
	unowned := func(role claim.Role, slot claim.Agent) func(*testing.T) []podWaiter {
		return func(*testing.T) []podWaiter {
			return unownedPodWaiters(rt, podUpdateIssue, podUpdatePod, []pods.PodWaitingStart{{Role: role, Slot: slot}})
		}
	}
	for _, tc := range []struct {
		name    string
		waiters func(*testing.T) []podWaiter
		role    claim.Role
		slot    claim.Agent
		want    string
	}{
		{name: "a claim of prober in the implementer's slot", role: prober, slot: implementer, want: unasked,
			waiters: func(t *testing.T) []podWaiter {
				return s.waitingRoles(podUpdateIssue, podUpdatePod, []supervise.Claim{keyedClaim(t, prober)}, nil, podPlanRoles{}, nil)
			}},
		{name: "the idle release's start of prober in the implementer's slot", role: prober, slot: implementer, want: unasked,
			waiters: unowned(prober, implementer)},
		{name: "the control: a claim of the checker in its own slot", role: checkerRole, slot: claim.Agent(checkerRole), want: deployment,
			waiters: func(t *testing.T) []podWaiter {
				return s.waitingRoles(podUpdateIssue, podUpdatePod, []supervise.Claim{waitingOn(t, checkerRole, podUpdatePod, "", true)}, nil, podPlanRoles{}, nil)
			}},
		{name: "the control: the idle release's start of the checker in its own slot", role: checkerRole, slot: claim.Agent(checkerRole), want: deployment,
			waiters: unowned(checkerRole, claim.Agent(checkerRole))},
		{name: "the control: the walk's start of the checker in the implementer's slot, asked of the plan", role: checkerRole, slot: implementer, want: deployment,
			waiters: func(t *testing.T) []podWaiter {
				waiting := []record.WaitingStart{{Role: checkerRole, Slot: implementer}}
				var asked []claim.Role
				reader := &supervision{runtime: rt, log: quietLogger(), planRole: func(_ context.Context, _ string, role claim.Role) (record.PlanRole, bool, error) {
					asked = append(asked, role)
					return record.PlanRole{}, false, nil
				}}
				plans := reader.readPodPlanRoles(context.Background(), podUpdateIssue, waiting, nil)
				if plans.err() != nil || !slices.Equal(asked, []claim.Role{checkerRole}) {
					t.Fatalf("the walk's reading asked the plan for %v and failed with %v, want one read of the checker, which answers", asked, plans.err())
				}
				return s.waitingRoles(podUpdateIssue, podUpdatePod, nil, waiting, plans, nil)
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			waiters := tc.waiters(t)
			if len(waiters) != 1 {
				t.Fatalf("the waits = %+v, want the one wait of the %s", waiters, tc.role)
			}
			w := waiters[0]
			if w.role != tc.role || w.slot != tc.slot || w.branch != "" || w.lack != (startLack{PodLack: runtime.PodLack{Role: true}}) || !w.lack.Any() {
				t.Errorf("the wait = %+v, want the %s's in the slot %s, taken for the role the pod lacks", w, tc.role, tc.slot)
			}
			if made := podMadeList(waiters); made != tc.want {
				t.Errorf("podMadeList = %q, want %q", made, tc.want)
			}
		})
	}
}
