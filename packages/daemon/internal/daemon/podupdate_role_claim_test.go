package daemon

// A claim of a role the issue's pod was built without, launched with no start row: an operator's
// spawn, a resume, the boot's launch of an unfinished claim. The runtime refuses such a launch
// with a wait that names the pod (runtime.AwaitsPodUpdate, an AwaitingPodRound too), so the
// machine charges nothing, tries again every minute and keeps the pod on the claim, and the walk
// opens the pod's round through that claim over a reason of runtime.DriftRoles. And the decline
// of the pod on record, one row of the issue whoever wrote it, holds that round back only where
// its read came after the oldest wait on the pod began (podKeepStands).

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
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
	m, _, err := r.sup.Create(r.ctx, supervise.Claim{Token: token, Project: podUpdateProject, Tree: podUpdateIssue, Issue: podUpdateIssue,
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

// The claims of the issue record two pods (groupPod answers split): the checker's launch waits on
// the pod built before the deployment defined it, while the implementer runs in the pod a
// replacement in flight built. The walk decides nothing of such an issue (reconcileIssuePodUpdate
// logs the split and returns), since it cannot say which pod the issue keeps: over the sweeps, with
// a start of the checker waiting as well, no round opens. The replacement landing ends the wait:
// the checker's next try, a minute on (startWaitsForPodRound), reads the pod the issue runs now,
// which runs every role, and launches there, charged nothing, so the claims record one pod again.
func TestAWaitWhileTheClaimsRecordTwoPodsEndsAtTheClaimsNextTry(t *testing.T) {
	t.Parallel()
	implementer := readyWorker(claim.RoleImplementer)
	implementer.pod = podUpdateReplacementPod
	rig := podBuiltBeforeChecker(t, implementer)
	rig.wantCheckerWaitsUncharged("the operator's spawn", rig.operatorSpawns())
	rig.startWaits(checkerRole, checkerWaits, true)
	rig.noRoundOver("while the claims record two pods", claim.RoleImplementer, checkerRole)

	rig.rt.OnSpawn, rig.rt.OnResume = nil, nil
	rig.retryLaunch()
	if c := rig.claimOf(checkerRole); c.Locator == nil || c.AwaitsPod != nil || c.Budgets.LaunchFailures != 0 {
		t.Fatalf("after its next try the checker records process %+v, waits on %+v and has %d launch failures; want it launched, waiting on nothing, uncharged",
			c.Locator, c.AwaitsPod, c.Budgets.LaunchFailures)
	}
}
