package daemon

// A claim of a role the issue's pod was built without, launched with no start row: an operator's
// spawn, a resume, the boot's launch of an unfinished claim (review 6102724697 of #5976, its
// second Medium). The runtime refuses such a launch with a wait that names the pod
// (runtime.AwaitsPodUpdate, an AwaitingPodRound too), so the machine charges nothing, tries again
// every minute and keeps the pod on the claim, and the walk opens the pod's round through that
// claim over a reason of runtime.DriftRoles. And the decline of the pod on record, one row of the
// issue whoever wrote it, holds that round back only where its read came after the oldest wait on
// the pod began; where it does, the controller is told once (the review's first Medium).

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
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
	r.refuseLaunchesOf(r.tokens[role], string(role), runtime.DriftReason{Kind: runtime.DriftRoles, Text: checkerRolesDrift})
}

// refuseLaunchesOf makes every launch of token's claim, a Spawn or a Resume, the Sandbox runtime's
// refusal of a pod built without lacks (runtime.AwaitsPodUpdate, in runtime.PodLacks's words),
// naming podUpdatePod by the claim's locator at that launch's own generation, and scripts drift as
// what that runtime reads of that locator for the claim's slot, none for a slot the pod holds.
func (r *podUpdateRig) refuseLaunchesOf(token claim.Token, lacks string, drift ...runtime.DriftReason) {
	r.t.Helper()
	refuse := func(method string) func(context.Context) error {
		return func(context.Context) error {
			launches := r.rt.CallsOf(method)
			spec := launches[len(launches)-1].Spec
			if spec.Claim != token {
				return nil
			}
			return fmt.Errorf("launch %s: %w", token, runtime.AwaitsPodUpdate(awaitedLocator(token, podUpdatePod, spec.Generation), podUpdateIssue, lacks))
		}
	}
	r.rt.OnResume, r.rt.OnSpawn = refuse("Resume"), refuse("Spawn")
	r.rt.ScriptPodDrift(token, drift...)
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

// podWaitHeldNotices is the reason of each pod-wait-held notice the sweep queued.
func (r *podUpdateRig) podWaitHeldNotices() []string {
	r.t.Helper()
	var reasons []string
	for _, notice := range r.notices() {
		if notice.Kind == record.PodWaitHeldNotice {
			reasons = append(reasons, notice.Reason)
		}
	}
	return reasons
}

// A decline of the pod whose read came before a start or a claim of the checker began to wait on
// it holds no round back: nothing asked the roles to push for that wait, so the round opens at the
// first sweep, whichever writer's row stands. A decline read after the wait began holds the round
// back for as long as it stands; for a claim that waits, the controller is then told once, over two
// sweeps, naming the checker, the pod and the work the read found. A start that waits on its row is
// told by its own fence (TestAStartThatWaitsBehindAStandingDeclineIsToldOnce), so the walk queues
// no notice for it. The control for the first case is the walk as it stood, which held the round
// back on any decline that stood, so no round opened.
func TestADeclineHoldsBackOnlyTheRoundOfAWaitThatBeganBeforeItsRead(t *testing.T) {
	t.Parallel()
	waits := []struct {
		name  string
		roles []podUpdateRole
		wait  func(*podUpdateRig)
		told  bool
	}{
		{name: "a start that waits", roles: []podUpdateRole{readyWorker(claim.RoleImplementer)},
			wait: func(r *podUpdateRig) { r.startWaits(checkerRole, checkerWaits) }},
		{name: "a claim that waits", roles: []podUpdateRole{readyWorker(claim.RoleImplementer)},
			wait: func(r *podUpdateRig) { r.wantCheckerWaitsUncharged("the operator's spawn", r.operatorSpawns()) }, told: true},
	}
	for _, writer := range declineWriters {
		for _, w := range waits {
			t.Run(w.name+" after "+writer.name, func(t *testing.T) {
				t.Parallel()
				rig := podBuiltBeforeChecker(t, w.roles...)
				writer.write(rig, rig.clock.Now())
				rig.clock.advance(time.Minute)
				w.wait(rig)
				rig.tick()
				rig.awaitRound(claim.RoleImplementer, podUpdateRound)
				if notices := rig.podWaitHeldNotices(); len(notices) != 0 {
					t.Errorf("the sweep told the controller %q, want nothing: the round opened", notices)
				}
			})
			t.Run(writer.name+" after "+w.name, func(t *testing.T) {
				t.Parallel()
				rig := podBuiltBeforeChecker(t, w.roles...)
				w.wait(rig)
				rig.clock.advance(time.Minute)
				writer.write(rig, rig.clock.Now())
				rig.sweepsSettled(2)
				rig.noRoundOver("while a decline read after the wait began stands", claim.RoleImplementer)
				notices := rig.podWaitHeldNotices()
				if !w.told {
					if len(notices) != 0 {
						t.Errorf("the sweeps told the controller %q, want nothing: the start's own fence tells", notices)
					}
					return
				}
				if len(notices) != 1 {
					t.Fatalf("the sweeps told the controller %d pod-wait-held notices (%q), want one", len(notices), notices)
				}
				for _, want := range []string{"checker", podUpdateIssue, podUpdatePod, "work that no branch or tag on origin holds", "starts or runs a turn"} {
					if !strings.Contains(notices[0], want) {
						t.Errorf("the notice %q does not name %q", notices[0], want)
					}
				}
			})
		}
	}
}

// Section C of the table of paths: a project's pause stopped the only role it owes a launch in the
// pod, the checker, a role the pod was built without; the pod's other role, the implementer, is
// stopped and owed none. The project resumes, and the checker's let-out (a resume by rule, with no
// start row) is refused for the pod's round, so no role of the pod becomes live, and the resume's
// end of the holds of pods with a live role (projectPause.endLiveHolds) leaves the pod's hold
// standing. Within one sweep the hold ends and the round opens over the pod, or the controller is
// told once what the checker waits on.
func TestAPauseHoldOfAPodWhoseOnlyOwedLaunchIsARoleItLacksEndsOrIsTold(t *testing.T) {
	t.Parallel()
	stopped := podUpdateRole{role: checkerRole, state: supervise.StateSuspended, suspendedBy: supervise.SuspendedByReleased}
	rig := podBuiltBeforeChecker(t, suspendedRole(claim.RoleImplementer, supervise.SuspendedByDaemon), stopped)
	pause := openLegionPause(t, rig.pool, rig.clock.Now())
	holdLegionPod(t, rig.st, pause, podUpdateIssue, rig.clock.Now())
	rig.clock.advance(time.Minute)
	endLegionPause(t, rig.pool, pause, rig.clock.Now())

	rig.refuseRoleThePodLacks(checkerRole)
	err := rig.machineOf(checkerRole).Handle(rig.ctx, supervise.RequestRuleResume{Claim: rig.tokens[checkerRole], Reason: "the pause ended"})
	rig.wantCheckerWaitsUncharged("the checker's resume after the pause", err)
	if _, err := rig.st.EndLivePausePodHold(rig.ctx, podUpdateProject, podUpdateIssue, store.PausePodHoldResumed, rig.clock.Now()); err != nil {
		t.Fatalf("the resume's end of the pod's hold: %v", err)
	}

	rig.tick()
	rig.awaitPosted(checkerRole)
	round, end, notices := rig.claimOf(checkerRole).UpdateRound, podHoldEnd(t, rig.pool, podUpdateIssue), rig.podWaitHeldNotices()
	if !(end != "" && round == podUpdateRound) && len(notices) != 1 {
		t.Fatalf("a sweep after the resume left the pod's hold ended as %q, the checker in round %q and the controller told %q; "+
			"want the hold ended and the round %s open, or one pod-wait-held notice", end, round, notices, podUpdateRound)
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

// The controller is told of each claim that waits on a pod whose round a decline holds back by the
// claim's token, not its role's, and by how the pod was made of what it lacks of that claim's slot
// and its step's role (awaitingWaiters, waitersNamed, podMade): a keyed agent's claim that runs in
// the checker's slot, which the pod lacks, re-roled onto the tester's step, a role the pod holds, is
// told by its slot, which the pod was made without, since the plan, not the deployment, names a
// keyed agent's slot; and two keyed agents' claims in slots the pod holds, re-roled onto the
// checker's step, are each told by their step's role, which the deployment defined after the pod
// was made: two waits of one role, one for each claim. A claim that records a process, or whose
// launch waits on another pod, is no wait on the pod. Each notice that names the waits says so,
// the decline's, the pause hold's and the one under a deployment with no idle release.
func TestAWaitOnAPodIsToldByTheClaimsTokenAndWhatThePodLacksOfIt(t *testing.T) {
	t.Parallel()
	rt := podRolesRuntime{lacks: map[claim.Role]string{checkerRole: podUpdatePod}}
	locator := func(token claim.Token, pod string) *runtime.Locator {
		loc := awaitedLocator(token, pod, 2)
		return &loc
	}
	awaiting := func(token claim.Token, role claim.Role, pod string) supervise.Claim {
		return supervise.Claim{Token: token, Issue: podUpdateIssue, Role: role, AwaitsPod: locator(token, pod)}
	}
	inChecker, inImplementer, inReviewer := keyedToken(t, checkerRole), keyedToken(t, claim.RoleImplementer), keyedToken(t, claim.RoleReviewer)
	running := supervise.Claim{Token: keyedToken(t, claim.RoleTester), Issue: podUpdateIssue, Role: checkerRole,
		Locator: locator(keyedToken(t, claim.RoleTester), podUpdatePod)}
	group := []supervise.Claim{
		awaiting(inChecker, claim.RoleTester, podUpdatePod),
		awaiting(inImplementer, checkerRole, podUpdatePod),
		running,
		awaiting(inReviewer, checkerRole, podUpdatePod),
		awaiting(keyedToken(t, claim.RoleMerger), checkerRole, "another-pod"),
	}
	// A supervisor with no store reads no plan, so checker, a role of the deployment, is judged as
	// the role of its step.
	waiters := awaitingWaiters(context.Background(), rt, &supervisor{log: quietLogger()}, podUpdateIssue, podUpdatePod, group)
	want := []podWaiter{
		{key: string(inChecker), role: claim.RoleTester, made: "without checker, the slot of the claim's agent"},
		{key: string(inImplementer), role: checkerRole, made: "before the deployment defined checker, the role of its step"},
		{key: string(inReviewer), role: checkerRole, made: "before the deployment defined checker, the role of its step"},
	}
	if !slices.Equal(waiters, want) {
		t.Fatalf("the waits on %s = %+v, want %+v", podUpdatePod, waiters, want)
	}
	roles, made := waitersNamed(waiters)
	for name, words := range map[string]string{
		"the decline's notice":    podWaitDeclinedWords(podUpdateIssue, podUpdatePod, roles, made, pods.IdleDecline{Reason: pods.DeclineUnpushedWork}, true),
		"the pause hold's notice": podWaitPauseHeldWords(podUpdateIssue, podUpdatePod, roles, made),
		"the notice with no idle release": podWaitWithNoReleaseWords(podUpdateIssue, podUpdatePod, api.ClaimNameInIssue(claim.RoleTester, inChecker),
			podMade(waitSlot(inChecker, claim.RoleTester), claim.RoleTester, "checker, the slot of the claim's agent")),
	} {
		if !strings.Contains(words, "made without checker, the slot of the claim's agent") || strings.Contains(words, "defined checker, the slot") {
			t.Errorf("%s %q does not say the pod was made without the slot checker, or says the deployment defined it", name, words)
		}
	}
	if words := podWaitDeclinedWords(podUpdateIssue, podUpdatePod, roles, made, pods.IdleDecline{Reason: pods.DeclineUnpushedWork}, true); !strings.Contains(words, "tester, checker of "+podUpdateIssue+" cannot start") ||
		!strings.Contains(words, "made without checker, the slot of the claim's agent and before the deployment defined checker, the role of its step") {
		t.Errorf("the decline's notice %q does not name both roles and how the pod was made of each", words)
	}
}

// How a wait on an issue's pod says the pod was made (podMade), from what runtime.PodLacks found
// it lacks: before the deployment defined a role it lacks, the role's own claim's slot among them;
// without the slot of a key's agent, which the plan names and no deployment defines, alone or with
// the role of its step, and so without the slot of a second agent of one role, a name no role has
// that the issue's plan gives it (`implementer-2`, claim.NumberedAgentName); and, where the runtime
// answers nothing it lacks, before the deployment defined the role alone.
func TestAWaitSaysThePodWasMadeWithoutASlotAndBeforeARole(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		slot    claim.Agent
		role    claim.Role
		lacking string
		want    string
	}{
		{"a role's own claim", claim.Agent(checkerRole), checkerRole, "checker", "before the deployment defined checker"},
		{"the role of a key's agent's step", claim.Agent(claim.RoleImplementer), checkerRole, "checker, the role of its step",
			"before the deployment defined checker, the role of its step"},
		{"the slot of a key's agent", "checker", claim.RoleTester, "checker, the slot of the claim's agent",
			"without checker, the slot of the claim's agent"},
		{"the slot and the role", "checker", "auditor", "checker, the slot of the claim's agent, and auditor, the role of its step",
			"without checker, the slot of the claim's agent, and auditor, the role of its step"},
		{"the slot of a second agent of one role", claim.NumberedAgentName(claim.RoleImplementer, 2), claim.RoleImplementer,
			"implementer-2, the slot of the claim's agent", "without implementer-2, the slot of the claim's agent"},
		{"nothing the runtime answers", claim.Agent(claim.RoleImplementer), checkerRole, "", "before the deployment defined checker, the role of its step"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := podMade(tc.slot, tc.role, tc.lacking); got != tc.want {
				t.Errorf("podMade(slot %q, role %q, %q) = %q, want %q", tc.slot, tc.role, tc.lacking, got, tc.want)
			}
		})
	}
}

// A keyed agent's claim in the implementer's slot, a slot the pod holds, re-roled to the checker,
// a role the pod was built without, and resumed by the operator with no start row: the runtime
// refuses the launch with a wait that names the pod by the claim's own locator, for the role of
// its step (runtime.AwaitsPodUpdate), so the machine charges nothing and keeps the pod on the
// claim. PodDrift reads that pod for the claim's slot, which the pod holds, and names no reason;
// the walk reads the role the claim holds now against the pod (awaitingRoleDrift) and opens the
// pod's round over a reason of runtime.DriftRoles that names the claim, with no mark of a drift
// that breaks. Without that reading no round would open, and the claim would wait every minute for
// a round nothing opens.
func TestAReRoledKeyedClaimOfARoleThePodLacksWaitsUnchargedAndOpensARound(t *testing.T) {
	t.Parallel()
	rig := podBuiltBeforeChecker(t, suspendedRole(claim.RoleImplementer, supervise.SuspendedByOperator))
	token := rig.tokens[claim.RoleImplementer]
	m := rig.machineOf(claim.RoleImplementer)
	if err := m.Rerole(rig.ctx, checkerRole); err != nil {
		t.Fatalf("re-role the implementer's claim to the checker: %v", err)
	}
	rig.refuseLaunchesOf(token, "checker, the role of its step")

	err := m.Handle(rig.ctx, supervise.RequestResume{Claim: token, By: supervise.SuspendedByOperator})
	if !errors.Is(err, runtime.ErrAwaitingPodRound) {
		t.Fatalf("the operator's resume answered %v, want the runtime's wait for the pod's round", err)
	}
	if c := rig.claimOf(claim.RoleImplementer); c.Role != checkerRole || c.Budgets.LaunchFailures != 0 || c.State == supervise.StateFailed ||
		c.Locator != nil || podOf(c.AwaitsPod) != podUpdatePod {
		t.Fatalf("after the resume the claim is %s as %s with %d launch failures, process %+v, waiting on %+v; want the checker, no failure charged, no process and the pod %s",
			c.State, c.Role, c.Budgets.LaunchFailures, c.Locator, c.AwaitsPod, podUpdatePod)
	}

	rig.tick()
	opened := rig.awaitRound(claim.RoleImplementer, podUpdateRound)
	if want := awaitingClaimReason(token, checkerRole, podUpdatePod); opened.UpdateReasons != want || runtime.Breaks(opened.UpdateReasons) {
		t.Errorf("the round records reasons %q, want %q, with no mark of a drift that breaks", opened.UpdateReasons, want)
	}
}
