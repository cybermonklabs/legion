package sandbox

import (
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// checkerToken is the claim of a role the deployment defines, checker, on the rig's issue.
var checkerToken = claim.Token("legion-legion-legion-208-checker")

// withChecker is a deployment that defines the role checker, acting as the review App.
func withChecker(o *Options) {
	o.RoleApps.Deployed = appauth.DeploymentApps{"checker": appauth.Review}
}

// podBuiltBeforeChecker is the rig's issue pod built by a runtime whose deployment defines no
// role, with the implementer launched in it and then suspended, so no claim records a process
// in the pod; then the daemon restarts with the role checker defined (secondRuntime, which makes
// the restarted runtime the rig's). It answers the implementer's locator.
func podBuiltBeforeChecker(t *testing.T, g *rig) runtime.Locator {
	t.Helper()
	loc := g.spawn(testSpec(t, deploymentImplementer, claim.RoleImplementer, testTree))
	if err := g.r.Suspend(g.ctx, loc); err != nil {
		t.Fatal(err)
	}
	secondRuntime(t, g, withChecker)()
	return loc
}

// A launch into a live pod that lacks the slot of its claim or the role of its step, both
// `checker` here (a claim named for its role), writes nothing and waits: it neither replaces the
// pod nor suspends its Sandbox, since that would delete the issue's disk with everything a role
// did not push, and only the pod's update round or its release replaces it. The runtime answers
// which issue's pod lacks which name. The refusal is a wait that names its pod
// (runtime.AwaitingPodRound), by the locator the launch's process in it would have had, so the
// supervisor charges nothing and keeps that pod on the claim; that pod read for the launch's own
// claim, whose slot the pod lacks, drifts on its roles (runtime.DriftRoles), which opens the
// daemon's round.
func TestALaunchOfARoleItsPodWasBuiltWithoutWritesNothingAndWaits(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	loc := podBuiltBeforeChecker(t, g)
	g.clearActions()

	_, err := g.r.Spawn(g.ctx, testSpec(t, checkerToken, "checker", testTree))
	if !errors.Is(err, runtime.ErrAwaitsPodUpdate) {
		t.Errorf("the checker's launch = %v, want an error that is runtime.ErrAwaitsPodUpdate", err)
	}
	refusal := wantRefusalNamesPod(t, "launch", err, loc)
	if writes := g.writes(); len(writes) > 0 {
		t.Errorf("the checker's launch wrote %v, want nothing written", writes)
	}
	pod := g.pod(loc.Sandbox.Name)
	if pod == nil || string(pod.UID) != loc.Sandbox.PodUID {
		t.Errorf("the issue's pod is %v, want the pod %s kept", pod, loc.Sandbox.PodUID)
	}
	if s := g.sandbox(loc.Sandbox.Name); s == nil || s.mode() == modeSuspended {
		t.Errorf("the issue's Sandbox is %v, want it kept running", s)
	}
	if uid, lacks := g.r.PodLacksRole(testTree, "checker"); !lacks || uid != loc.Sandbox.PodUID {
		t.Errorf("PodLacksRole(checker) = %q, %v; want %q, true", uid, lacks, loc.Sandbox.PodUID)
	}
	if uid, lacks := g.r.PodLacksRole(testTree, claim.RoleTester); lacks {
		t.Errorf("PodLacksRole(tester) = %q, true; want false: the pod was built with the tester", uid)
	}
	if refusal != nil {
		drifted := driftReasonsOf(t, g, g.r, refusal.Pod)
		if !slices.Equal(drifted.Kinds(), []runtime.DriftKind{runtime.DriftRoles}) {
			t.Errorf("PodDrift of the pod the refusal names, read for the checker = %+v, want one reason of the kind %q", drifted, runtime.DriftRoles)
		}
	}
}

// wantRefusalNamesPod holds err, the refusal of the checker's what, to a wait for the pod's round
// that names the live pod of loc (runtime.AwaitingPodRound) by the checker's own locator in it, and
// answers that refusal, nil where err is none.
func wantRefusalNamesPod(t *testing.T, what string, err error, loc runtime.Locator) *runtime.AwaitingPodRound {
	t.Helper()
	var refusal *runtime.AwaitingPodRound
	if !errors.As(err, &refusal) || !errors.Is(err, runtime.ErrAwaitingPodRound) {
		t.Errorf("the checker's %s = %v, want a wait that names its pod (runtime.AwaitingPodRound)", what, err)
		return nil
	}
	if refusal.Pod.Claim != checkerToken || refusal.Pod.Sandbox == nil || refusal.Pod.Sandbox.PodUID != loc.Sandbox.PodUID ||
		refusal.Pod.Sandbox.Name != loc.Sandbox.Name {
		t.Errorf("the checker's %s names the pod %+v, want the checker's locator in the live pod %s of %s",
			what, refusal.Pod, loc.Sandbox.PodUID, loc.Sandbox.Name)
	}
	return refusal
}

// One of Legion's roles, in its own claim's slot, still launches into a pod built before a role of
// the deployment: the pod is judged by the slots and roles it was built with, so the missing
// Secret of the deployment's role is no reason to replace it.
func TestABuiltinRoleLaunchesIntoAPodBuiltBeforeADeploymentRole(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	loc := podBuiltBeforeChecker(t, g)

	tester := g.spawn(workerSpec(t))
	if tester.Sandbox.PodUID != loc.Sandbox.PodUID {
		t.Errorf("the tester was launched into the pod %s, want the kept pod %s", tester.Sandbox.PodUID, loc.Sandbox.PodUID)
	}
}

// A pod built before a role of the deployment drifts on its roles only where it is read for that
// role, whether or not its template records the configuration it was built from. Read for the
// implementer's claim alone, a role it was built with, it drifts on no kind at all, so nothing
// opens a round over it for the role the deployment added. Read for the implementer's and a
// checker's slots by the issue (IssuePodDrift, as the daemon reads it for the slots of the issue's
// claims), it drifts on its roles, of the kind a start waits on, which drains and opens a round at
// once, and the phrase names the roles it was built with and the role it lacks. A pod built with
// that role names no such reason.
func TestAPodBuiltBeforeARoleDriftsOnItsRoles(t *testing.T) {
	t.Parallel()
	want := []string{"roles architect, planner, implementer, tester, reviewer, merger, without checker"}
	readFor := []claim.Agent{claim.Agent(claim.RoleImplementer), "checker"}
	g := newRig(t, nil)
	loc := g.spawn(testSpec(t, deploymentImplementer, claim.RoleImplementer, testTree))
	restarted := secondRuntime(t, g, withChecker)()
	for _, pod := range []string{"a pod", "a pod written before the shape record"} {
		if pod != "a pod" {
			forgetPodShape(t, g, restarted, loc.Sandbox.Name)
		}
		if drifted := driftOf(t, g, restarted, loc); len(drifted) > 0 {
			t.Errorf("PodDrift of %s read for the implementer = %q, want no reason: every role it is read for keeps working in it", pod, drifted)
		}
		drifted, err := restarted.IssuePodDrift(g.ctx, testTree, loc.Sandbox.PodUID, readFor)
		if err != nil {
			t.Fatalf("IssuePodDrift of %s: %v", pod, err)
		}
		if !slices.Equal(drifted.Texts(), want) || !slices.Equal(drifted.Kinds(), []runtime.DriftKind{runtime.DriftRoles}) {
			t.Errorf("IssuePodDrift of %s read for %v = %+v, want %q of the kind %q", pod, readFor, drifted, want, runtime.DriftRoles)
		}
	}

	built := deploymentRig(t)
	withRole := built.spawn(testSpec(t, deploymentImplementer, claim.RoleImplementer, testTree))
	drifted := driftOf(t, built, built.r, withRole)
	byIssue, err := built.r.IssuePodDrift(built.ctx, testTree, withRole.Sandbox.PodUID, readFor)
	if err != nil {
		t.Fatalf("IssuePodDrift of a pod built with every role: %v", err)
	}
	for _, reason := range append(drifted, byIssue.Texts()...) {
		if strings.HasPrefix(reason, "roles ") {
			t.Errorf("the drift of a pod built with every role names %q, want no roles reason", reason)
		}
	}
}

// A launch the supervisor makes itself — an operator's resume of a deployment role's claim, which
// reaches the runtime with no outbox row to wait on — meets the same refusal through
// Resume, and its text names the pod and the role, so the operator who reads the claim's last
// start failure can tell which pod holds the role back.
func TestALaunchTheSupervisorMakesIntoAPodBuiltWithoutItsRoleIsRefusedNamingThePodAndTheRole(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	loc := podBuiltBeforeChecker(t, g)
	g.clearActions()

	spec := testSpec(t, checkerToken, "checker", testTree)
	spec.Generation, spec.BootToken, spec.ResumeSessionFile = 2, "boot-checker-g2", resumeSession
	_, err := g.r.Resume(g.ctx, nil, spec)
	if !errors.Is(err, runtime.ErrAwaitsPodUpdate) {
		t.Errorf("the checker's resume = %v, want an error that is runtime.ErrAwaitsPodUpdate", err)
	}
	wantRefusalNamesPod(t, "resume", err, loc)
	if err == nil || !strings.Contains(err.Error(), loc.Sandbox.PodUID) || !strings.Contains(err.Error(), "checker") {
		t.Errorf("the checker's resume = %v, want its text to name the pod %s and the checker", err, loc.Sandbox.PodUID)
	}
	if writes := g.writes(); len(writes) > 0 {
		t.Errorf("the checker's resume wrote %v, want nothing written", writes)
	}
	if pod := g.pod(loc.Sandbox.Name); pod == nil || string(pod.UID) != loc.Sandbox.PodUID {
		t.Errorf("the issue's pod is %v, want the pod %s kept", pod, loc.Sandbox.PodUID)
	}
}

// A claim runs in the slot of its agent (claim.Token.Slot) and on the role of its step, and a
// launch into a pod the runtime keeps needs both of that pod: the slot's launcher, Secret and
// volumes, and the role's own resources, its role_config_files overlays among them. A slot is named
// by its agent, not by its step's role, so a launch into a pod built before a role of the
// deployment waits where the pod lacks either, its text naming the one it lacks, and goes on where
// it holds both. The wait names the pod by the locator of the launching claim
// (runtime.AwaitingPodRound), its token and not its step's role, so the supervisor keeps that pod
// on the claim; where the pod lacks the claim's slot, the pod read through that locator, for that
// slot, drifts on its roles (runtime.DriftRoles), which opens the daemon's round.
func TestALaunchIntoAKeptPodWaitsForTheSlotOfItsClaimAndTheRoleOfItsStep(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		token claim.Token
		role  claim.Role
		// lacks is what the refusal names, "" for a launch that goes on.
		lacks string
	}{
		{"the pod lacks the slot of the claim's agent", checkerToken, claim.RoleTester, "checker, the slot of the claim's agent"},
		{"the pod lacks the role of the step", workerToken, "checker", "checker, the role of its step"},
		{"the pod holds the slot and the role", workerToken, claim.RoleReviewer, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newRig(t, nil)
			loc := podBuiltBeforeChecker(t, g)
			g.clearActions()
			spec := testSpec(t, tc.token, tc.role, testTree)
			if tc.lacks == "" {
				if launched := g.spawn(spec); launched.Sandbox.PodUID != loc.Sandbox.PodUID {
					t.Errorf("the launch went into the pod %s, want the kept pod %s", launched.Sandbox.PodUID, loc.Sandbox.PodUID)
				}
				return
			}
			_, err := g.r.Spawn(g.ctx, spec)
			if !errors.Is(err, runtime.ErrAwaitsPodUpdate) {
				t.Errorf("the launch = %v, want an error that is runtime.ErrAwaitsPodUpdate", err)
			}
			if err == nil || !strings.Contains(err.Error(), tc.lacks) || !strings.Contains(err.Error(), loc.Sandbox.PodUID) {
				t.Errorf("the launch = %v, want its text to name %s and the pod %s", err, tc.lacks, loc.Sandbox.PodUID)
			}
			var refusal *runtime.AwaitingPodRound
			if !errors.As(err, &refusal) || refusal.Pod.Claim != tc.token || refusal.Pod.Sandbox == nil ||
				refusal.Pod.Sandbox.PodUID != loc.Sandbox.PodUID || refusal.Pod.Sandbox.Name != loc.Sandbox.Name {
				t.Fatalf("the launch = %v, want a wait that names the live pod %s of %s by the locator of the claim %s (runtime.AwaitingPodRound)",
					err, loc.Sandbox.PodUID, loc.Sandbox.Name, tc.token)
			}
			if tc.token == checkerToken {
				if drifted := driftReasonsOf(t, g, g.r, refusal.Pod); !slices.Equal(drifted.Kinds(), []runtime.DriftKind{runtime.DriftRoles}) {
					t.Errorf("PodDrift of the pod the refusal names, read for the slot of %s = %+v, want one reason of the kind %q", tc.token, drifted, runtime.DriftRoles)
				}
			}
			if writes := g.writes(); len(writes) > 0 {
				t.Errorf("the launch wrote %v, want nothing written", writes)
			}
			if pod := g.pod(loc.Sandbox.Name); pod == nil || string(pod.UID) != loc.Sandbox.PodUID {
				t.Errorf("the issue's pod is %v, want the pod %s kept", pod, loc.Sandbox.PodUID)
			}
		})
	}
}

// A role the issue's plan defines has no pod resources of its own: its launch names none of the
// overlays role_config_files names for its name (launch.overlays, runtime.SpawnSpec.PlanRole), and
// it acts as the App of its type in the slot it runs in. So a launch of it into a kept pod needs
// that slot alone: the plan's coder, of the type implementation, keyed with the implementer (plan
// `implementer:a coder:a`), runs in the implementer's slot, which the pod holds, and launches into
// that pod though the pod has no slot named coder, which no build or drift ever gives it. The
// control is the same launch of a coder no plan defines (PlanRole false), whose own resources the
// pod lacks: it waits for the pod's update round, naming coder as the role of its step.
//
// The fault it guards: the plan's coder waits as the control does, and no round ever comes.
func TestALaunchOfARoleOfThePlanIntoAKeptPodNeedsItsSlotAlone(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		planRole bool
	}{
		{"the plan's coder", true},
		{"the control: a coder no plan defines", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newRig(t, nil, withProjectTokensOf(refusingOwnerTokens{refuse: new(atomic.Bool)}, planOfTheRigsIssue))
			loc := g.spawn(testSpec(t, deploymentImplementer, claim.RoleImplementer, testTree))
			spec := testSpec(t, deploymentImplementer, "coder", testTree)
			spec.PlanRole = tc.planRole
			spec.Generation, spec.BootToken, spec.ResumeSessionFile = 2, "boot-coder-g2", resumeSession
			kept, err := g.r.Resume(g.ctx, &loc, spec)
			if !tc.planRole {
				if !errors.Is(err, runtime.ErrAwaitsPodUpdate) || !strings.Contains(err.Error(), "coder, the role of its step") {
					t.Errorf("the launch = %v, want a wait that is runtime.ErrAwaitsPodUpdate naming coder as the role of its step", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("the launch of the plan's coder into the kept pod = %v, want it launched", err)
			}
			if kept.Sandbox.PodUID != loc.Sandbox.PodUID {
				t.Errorf("the launch went into the pod %s, want the kept pod %s", kept.Sandbox.PodUID, loc.Sandbox.PodUID)
			}
		})
	}
}

// The gh refresh of a pod built before a role of the deployment reads the Secrets of the roles the
// pod was built with, its own --role values, and never the Secret the pod has no role of: that
// read would fail at every tick and log a failed refresh for a role no process of the pod runs.
func TestTheRefreshOfAPodBuiltBeforeARoleReadsNoSecretOfThatRole(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	loc := g.spawn(testSpec(t, deploymentImplementer, claim.RoleImplementer, testTree))
	restarted := secondRuntime(t, g, withChecker)()
	g.clearActions()
	restarted.refreshGitHubCredentials(g.ctx)
	read := map[string]bool{}
	for _, a := range g.requests() {
		if a.verb == "get" && a.resource == "secrets" {
			read[a.name] = true
		}
	}
	if !read[roleSecretName(loc.Sandbox.Name, claim.RoleImplementer)] {
		t.Fatalf("the refresh read the Secrets %v, want the implementer's among them: the pod was built with it", read)
	}
	if checker := roleSecretName(loc.Sandbox.Name, "checker"); read[checker] {
		t.Errorf("the refresh read %s, want no read of a Secret of a role the pod was built without", checker)
	}
}

// A pod the Agent Sandbox controller recreated from a template built before a role of the
// deployment is bound at its launchers' hello as any recreated pod is: the binding writes the
// Secret of each role the pod was built with (templateRoles) and asks for none of the role it was
// built without, whose Secret no launch wrote, so the hello is accepted and the next launch keeps
// the pod. The control is the binding that asked for every role of the runtime now, the checker's
// among them, which failed on that Secret at every hello.
func TestAPodRecreatedFromATemplateBuiltBeforeARoleIsBoundAtItsLaunchersHello(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	first := g.spawn(testSpec(t, deploymentImplementer, claim.RoleImplementer, testTree))
	secondRuntime(t, g, withChecker)()
	name := first.Sandbox.Name
	recreated := g.recreatePod(name, first.Sandbox.PodUID)

	if handler, _, reason := g.r.LauncherResolver()(rigLauncherHello(g, name, recreated, claim.RoleTester)); handler == nil {
		t.Fatalf("the tester launcher of the recreated pod %s was refused: %s", recreated, reason)
	}
	wantBound(t, g, name, recreated, claim.Roles...)
	if checker := roleSecretName(name, "checker"); g.secret(checker) != nil {
		t.Errorf("the binding wrote %s, a Secret of a role the pod was built without", checker)
	}
}
