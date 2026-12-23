package sandbox

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/sjawhar/envoy/logtest"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// deploymentImplementer is the implementer of the rig's issue, LEGION-208.
var deploymentImplementer = claim.Token("legion-legion-legion-208-implementer")

// switchedPlan is the plan in force of the rig's issue as a case moves it: while defines holds, it
// defines checker, of the type implementation, and no plan of another issue defines a role.
type switchedPlan struct{ defines atomic.Bool }

// planned is the plan's answer for role on issue (appauth.RoleApps.Plan).
func (p *switchedPlan) planned(_ context.Context, issue string, role claim.Role) (appauth.Planned, error) {
	if issue == testTree && role == "checker" && p.defines.Load() {
		return appauth.Planned{Defines: true, Type: plan.TypeImplementation}, nil
	}
	return appauth.Planned{}, nil
}

// checkerSpec is the launch of token as the role checker of the rig's issue's plan.
func checkerSpec(t *testing.T, token claim.Token) runtime.SpawnSpec {
	t.Helper()
	spec := testSpec(t, token, "checker", testTree)
	spec.PlanRole = true
	return spec
}

// droppedCheckerRig is the sandbox rig of an issue whose plan in force no longer defines the
// checker, with the daemon's own gh answers and, where keyed is set, the reviewer's claim stored
// as a key's at a step of the checker (keyedReviewerAtADroppedStep).
func droppedCheckerRig(t *testing.T, keyed bool) *rig {
	t.Helper()
	options := []rigOption{withProjectTokens(refusingOwnerTokens{refuse: new(atomic.Bool)})}
	if keyed {
		options = append(options, keyedReviewerAtADroppedStep(t))
	}
	return newRig(t, nil, options...)
}

// keyedReviewerAtADroppedStep answers a rig option whose runtime reads the plan's agents
// (Store.PlanAgents, through storedPlanSlots) and the claims that hold its pods' slots
// (Store.IssuesClaims, slotHolders) from a database where key k first ran a step of the reviewer
// and later a step of the checker, a role no plan in force defines, and where the reviewer's claim
// holds k's session at the checker's step. So k keeps the name reviewer, the name of the
// reviewer's own claim (pods.ClaimNameReserved), which therefore gets no named slot, and a fresh
// implementation key takes implementer-2.
func keyedReviewerAtADroppedStep(t *testing.T) rigOption {
	t.Helper()
	st := keptPodStore(t)
	ctx := t.Context()
	reviewer, err := claim.NewToken(testProject, testTree, claim.RoleReviewer)
	if err != nil {
		t.Fatal(err)
	}
	_, next := keyRetainedPlan(t, st, record.PlanStep{Role: "reviewer", Type: "review"}, "check", "checker")
	if next[0].Agent != "reviewer" || next[1].Agent != "implementer-2" {
		t.Fatalf("retained/fresh names = %s/%s, want reviewer/implementer-2", next[0].Agent, next[1].Agent)
	}
	check := next[0]
	if err := st.PutClaim(ctx, supervise.Claim{Token: reviewer, Project: testProject, Tree: testTree, Issue: testTree,
		Role: claim.Role(check.Role), Generation: 1, State: supervise.StateIdle, SessionAgent: check.PlanAgent().ID()}); err != nil {
		t.Fatalf("store the reviewer's claim at the checker's step: %v", err)
	}
	agents, err := st.PlanAgents(ctx, testProject, testTree)
	if want := map[claim.Agent]claim.Role{"implementer-2": claim.RoleImplementer}; err != nil || !maps.Equal(agents, want) {
		t.Fatalf("the stored plan's agents = %v (%v), want %v: no named slot for the reviewer's retained name", agents, err, want)
	}
	claims, err := st.IssuesClaims(ctx, testProject, []string{testTree})
	if err != nil || len(claims) != 1 || claims[0].Token != reviewer || claims[0].Role != "checker" {
		t.Fatalf("the stored claims of %s = %+v (%v), want the reviewer's alone, at the checker's step", testTree, claims, err)
	}
	source := &storedPlanSlots{plans: st}
	return withOptions(func(o *Options) { source.Store, o.Store = o.Store, storedSlotHolders{source} })
}

// storedSlotHolders is storedPlanSlots that reads the stored claims holding an issue pod's slots
// (Store.IssuesClaims, slotHolders) from the same database as the plan's agents.
type storedSlotHolders struct{ *storedPlanSlots }

func (s storedSlotHolders) IssuesClaims(ctx context.Context, project string, issues []string) ([]supervise.Claim, error) {
	return s.plans.IssuesClaims(ctx, project, issues)
}

// The reviewer's stored role names no App. Building the implementer's pod should use the
// reviewer's own App for that slot. A later refresh must skip it without a warning. The same build
// holds where the reviewer's name is a key's, the store holding that key's claim at a step of the
// dropped checker under the plan that moved it there (keyedReviewerAtADroppedStep), read as the
// daemon reads them: the reviewer's slot holds the review App and records no launch, the plan's
// implementer-2 holds the implement App, and the pod builds no checker slot.
func TestABuildWritesTheSlotOfAClaimWhoseRoleNamesNoAppAsOneNoClaimRunsIn(t *testing.T) {
	t.Parallel()
	const checker claim.Role = "checker"
	reviewer := claim.Token("legion-legion-legion-208-reviewer")
	first, second := "first", "second"
	tokens := generationTokens{refusingOwnerTokens: refusingOwnerTokens{refuse: new(atomic.Bool)}}
	tokens.lease.Store(&first)
	logs := &logtest.Buffer{}
	g := newRig(t, nil,
		withOptions(func(o *Options) { o.Log = slog.New(slog.NewTextHandler(logs, nil)) }),
		withProjectTokens(&tokens))
	g.store.mu.Lock()
	g.store.claims = append(g.store.claims, supervise.Claim{Token: reviewer, Project: testProject, Issue: testTree, Role: checker, Generation: 1})
	g.store.mu.Unlock()
	name := g.spawn(testSpec(t, deploymentImplementer, claim.RoleImplementer, testTree)).Sandbox.Name
	const initialReview = "ghs_review_first_sjawhar"
	if got := slotHostsToken(t, g, name, claim.RoleReviewer); got != initialReview {
		t.Fatalf("the build wrote %q into the reviewer slot, want %q", got, initialReview)
	}

	tokens.lease.Store(&second)
	g.r.refreshGitHubCredentials(g.ctx)
	if failed := linesHolding(logs.String(), "github credential refresh failed"); len(failed) > 0 {
		t.Errorf("the tick logged %q, want no refusal for the dropped role", failed)
	}
	if got := slotHostsToken(t, g, name, claim.RoleReviewer); got != initialReview {
		t.Errorf("the tick left %q in the reviewer slot, want the build's %q", got, initialReview)
	}
	if got := slotHostsToken(t, g, name, claim.RoleImplementer); got != "ghs_implement_second_sjawhar" {
		t.Errorf("the tick left %q in the implementer slot, want the new implement lease", got)
	}

	t.Run("the reviewer's slot, whose keyed claim is stored at a step of the dropped checker", func(t *testing.T) {
		keyedTokens := generationTokens{refusingOwnerTokens: refusingOwnerTokens{refuse: new(atomic.Bool)}}
		keyedTokens.lease.Store(&first)
		keyedRig := newRig(t, nil, withProjectTokens(&keyedTokens), keyedReviewerAtADroppedStep(t))
		keyedName := keyedRig.spawn(testSpec(t, deploymentImplementer, claim.RoleImplementer, testTree)).Sandbox.Name
		if built, want := templateRoles(keyedRig.sandbox(keyedName)), append(slices.Clone(claim.Roles), "implementer-2"); !slices.Equal(built, want) {
			t.Errorf("the pod's template binds the slots %v, want %v: the reviewer's own slot, the plan's implementer-2 and no checker", built, want)
		}
		if got := slotHostsToken(t, keyedRig, keyedName, claim.RoleReviewer); got != initialReview {
			t.Errorf("the build wrote %q into the reviewer slot, want the review App's %q, as into a slot no claim runs in", got, initialReview)
		}
		if launched := keyedRig.secret(roleSecretName(keyedName, claim.RoleReviewer)).Annotations[launchedRoleAnnotation]; launched != "" {
			t.Errorf("the reviewer slot's Secret records the launch %q, want none", launched)
		}
		for _, slot := range []claim.Role{claim.RoleImplementer, "implementer-2"} {
			if got := slotHostsToken(t, keyedRig, keyedName, slot); got != "ghs_implement_first_sjawhar" {
				t.Errorf("the build wrote %q into the %s slot, want the implement App's lease", got, slot)
			}
		}
		if secret := keyedRig.secret(roleSecretName(keyedName, checker)); secret != nil {
			t.Errorf("the Sandbox owns the Secret %s, of a checker slot", secret.Name)
		}
	})
}

type generationTokens struct {
	refusingOwnerTokens
	lease atomic.Pointer[string]
}

func (g *generationTokens) Token(_ context.Context, app appauth.AppRole, owner string) (appauth.Lease, error) {
	return appauth.Lease{Token: "ghs_" + string(app) + "_" + *g.lease.Load() + "_" + owner, ExpiresAt: staticCredentialExpiry}, nil
}

// The launcher of the slot of an agent of the issue's plan is accepted on its issue's pod as one of
// Legion's is, and a role that is neither a role of the pod nor a slot of it is refused.
func TestALauncherOfAPlansSlotIsAccepted(t *testing.T) {
	t.Parallel()
	g := planRig(t, withPlanAgents(map[claim.Agent]claim.Role{"coder": "coder"}))
	loc := g.spawn(testSpec(t, deploymentImplementer, claim.RoleImplementer, testTree))
	name := loc.Sandbox.Name
	secret := g.secret(roleSecretName(name, "coder"))
	if secret == nil {
		t.Fatalf("the pod has no coder Secret")
	}
	accept := g.r.LauncherResolver()
	hello := shimwire.LauncherHello{Token: string(secret.Data[LauncherTokenFile]), Sandbox: name, Role: "coder", PodUID: loc.Sandbox.PodUID, LauncherID: "l-coder"}
	if handler, _, reason := accept(hello); handler == nil {
		t.Errorf("the coder's launcher was refused: %s", reason)
	}
	ghost := hello
	ghost.Role = "ghost"
	if handler, _, reason := accept(ghost); handler != nil || reason != "launcher role is not one of its pod's roles" {
		t.Errorf("a launcher of ghost = %v, %q; want the refusal %q", handler != nil, reason, "launcher role is not one of its pod's roles")
	}
}

// The launcher of a slot whose role the issue's plan stopped defining after the pod was built with
// it can still reconnect to the restarted daemon and be stopped: its pod's template names the
// slot, so a hello of it is judged by its token, and the refresh passes over it without a word.
func TestALauncherOfADroppedRoleCanReconnectAndStop(t *testing.T) {
	t.Parallel()
	const checker claim.Role = "checker"
	p := &switchedPlan{}
	p.defines.Store(true)
	g := newRig(t, nil, withProjectTokensOf(refusingOwnerTokens{refuse: new(atomic.Bool)}, p.planned),
		withPlanAgents(map[claim.Agent]claim.Role{"checker": checker}))
	token, err := claim.NewToken(testProject, testTree, checker)
	if err != nil {
		t.Fatal(err)
	}
	loc := g.spawn(checkerSpec(t, token))
	if g.secret(roleSecretName(loc.Sandbox.Name, checker)) == nil {
		t.Fatalf("the pod has no checker Secret: the case's premise")
	}
	p.defines.Store(false)
	g.store.plan(testTree, nil)
	logs := &logtest.Buffer{}
	restarted := secondRuntime(t, g, func(o *Options) {
		*o = g.opts
		o.Log = slog.New(slog.NewTextHandler(logs, nil))
		withProjectTokensOf(refusingOwnerTokens{refuse: new(atomic.Bool)}, p.planned)(g, o)
	})()

	hello := rigLauncherHello(g, loc.Sandbox.Name, loc.Sandbox.PodUID, checker)
	hello.Token += "-wrong"
	if handler, _, reason := restarted.LauncherResolver()(hello); handler != nil || reason != "launcher token is not current" {
		t.Errorf("dropped role with a wrong token: accepted=%t, refusal=%q", handler != nil, reason)
	}

	restarted.refreshGitHubCredentials(g.ctx)
	for _, line := range strings.Split(logs.String(), "\n") {
		if strings.Contains(line, "github credential refresh failed") && strings.Contains(line, "role=checker") {
			t.Errorf("refresh tried the dropped role: %s", line)
		}
	}

	launcher := redial(t, g, token, loc.Sandbox.Generation, false)
	if err := restarted.Suspend(g.ctx, loc); err != nil {
		t.Fatal(err)
	}
	if got, want := launcher.commands(), fmt.Sprintf("stop %d", loc.Sandbox.Generation); got != want {
		t.Errorf("dropped role's launcher received %q, want %q", got, want)
	}
}

// The launcher credential a runtime holds for a role's Secret goes with its Sandbox: the
// credential of each role the Sandbox's stored template names, a role the runtime does not hold
// among them (forgetLauncherCredentials over sandboxRoles). No deleted Sandbox's role keeps a
// credential cached. The control is the forget over the runtime's roles alone, which keeps the
// credentials of both roles here.
func TestTheLauncherCredentialOfARoleTheTemplateNamesIsForgottenWithItsSandbox(t *testing.T) {
	t.Parallel()
	r, err := configure(testOptions())
	if err != nil {
		t.Fatal(err)
	}
	name := SandboxName(deploymentImplementer)
	s := &sandbox{ObjectMeta: metav1.ObjectMeta{Name: name, UID: "uid-sandbox", Labels: map[string]string{labelIssue: "LEGION-208"}}}
	s.Spec.PodTemplate.Spec.Containers = []corev1.Container{{Name: runtime.IssuePodContainer,
		Command: []string{"legion", "launcher", "--roles-dir", RolesDir, "--role", "implementer", "--role", "checker", "--role", "ghost"}}}
	for _, role := range []claim.Role{"checker", "ghost"} {
		secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: roleSecretName(name, role)}, Data: map[string][]byte{LauncherTokenFile: []byte("token")}}
		r.cacheLauncherCredential(s, secret)
		if _, held := r.launcherAuth.lookup(secret.Name, s.UID); !held {
			t.Fatalf("the %s's credential was not cached", role)
		}
	}
	r.forgetLauncherCredentials(s)
	for _, role := range []claim.Role{"checker", "ghost"} {
		if _, held := r.launcherAuth.lookup(roleSecretName(name, role), s.UID); held {
			t.Errorf("the %s's launcher credential is still held after its Sandbox %s was forgotten", role, name)
		}
	}
}

// The release of a kept volume deletes the role Secret of each slot the Sandbox's pod was built
// with, the slot of an agent the issue's plan no longer names among them: the coder's Secret,
// which holds its launcher token and the gh files of its App, goes with the others
// (deleteIssueSecrets over the stored template's roles, builtRoles, as well as Runtime.issueRoles).
// The control is the loop over the runtime's roles alone, which leaves the coder's Secret behind.
func TestTheReleaseOfAKeptVolumeDeletesTheSecretOfASlotThePlanDropped(t *testing.T) {
	t.Parallel()
	planned := func(_ context.Context, issue string, role claim.Role) (appauth.Planned, error) {
		if issue == childIssue && role == "coder" {
			return appauth.Planned{Defines: true, Type: plan.TypeImplementation}, nil
		}
		return appauth.Planned{}, nil
	}
	g := newRig(t, nil,
		withOptions(keptVolumes(SandboxMicroVM)),
		withProjectTokensOf(refusingOwnerTokens{refuse: new(atomic.Bool)}, planned),
		func(_ *rig, o *Options) {
			o.Store.(*fakeStore).plan(childIssue, map[claim.Agent]claim.Role{"coder": "coder"})
		})
	g.spawn(childSpec(t))
	name := SandboxName(childToken)
	coder := roleSecretName(name, "coder")
	if g.secret(coder) == nil {
		t.Fatalf("the running pod's Sandbox has no Secret %s", coder)
	}
	g.store.plan(childIssue, nil)

	if released, err := g.r.ReleaseIssue(g.ctx, childIssue, testTree, authorized, nil); err != nil || !released {
		t.Fatalf("ReleaseIssue = %t, %v; want the running kept Sandbox released", released, err)
	}

	if s := g.sandbox(name); s == nil || !ownsKeptVolume(s) {
		t.Fatalf("after the release the issue's Sandbox is %+v, want it kept with its volume", s)
	}
	if g.secret(coder) != nil {
		t.Errorf("the release left the Secret %s of the coder, a slot the pod was built with, want it deleted", coder)
	}
}

// A launch that replaces an issue pod deletes the role Secret of each slot the old pod was built
// with that the new pod is not, the slot of an agent the issue's plan no longer names
// (deleteRoleSecrets): the new template no longer names that slot, so no later release of the
// Sandbox could find the Secret, which holds the slot's launcher token and a copy of its App's
// token. Here the plan dropped the coder, and the tester's Secret is gone, so the next launch holds
// the pod unbound (launcherBound) and replaces it. The control is the replacement without that
// delete, which leaves the coder's Secret behind.
func TestAReplacementDeletesTheSecretOfASlotThePlanDropped(t *testing.T) {
	t.Parallel()
	g := planRig(t, withPlanAgents(map[claim.Agent]claim.Role{"coder": "coder"}))
	loc := g.spawn(testSpec(t, deploymentImplementer, claim.RoleImplementer, testTree))
	name := loc.Sandbox.Name
	coder := roleSecretName(name, "coder")
	if g.secret(coder) == nil {
		t.Fatalf("the running pod's Sandbox has no Secret %s", coder)
	}
	g.store.plan(testTree, nil)
	if err := g.kube.CoreV1().Secrets(testNamespace).Delete(g.ctx, roleSecretName(name, claim.RoleTester), metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}

	tester, err := claim.NewToken(testProject, testTree, claim.RoleTester)
	if err != nil {
		t.Fatal(err)
	}
	next := g.spawn(testSpec(t, tester, claim.RoleTester, testTree))
	if next.Sandbox.PodUID == loc.Sandbox.PodUID {
		t.Fatalf("the tester's launch kept the pod %s, whose tester Secret is gone, want it replaced", loc.Sandbox.PodUID)
	}
	if g.secret(coder) != nil {
		t.Errorf("the replacement left the Secret %s of the coder, a slot the new pod is not built with, want it deleted", coder)
	}
	if g.secret(roleSecretName(name, claim.RoleReviewer)) == nil {
		t.Errorf("the replacement deleted the Secret of the reviewer, a role the new pod runs")
	}
}

// An agent of the plan whose first step's role names no App — the checker, which the plan in force
// does not define — gets no slot: a new pod builds the runtime's roles and no checker or
// checker-2, owns no Secret for either, and the implementer's launch into it starts. The update
// sweep reads the slots from the same rule (agentSlots), so the pod does not drift for the two it
// lacks, sweep after sweep. Once the plan defines the checker, the sweep reads checker and
// checker-2 as slots the pod lacks.
func TestAnAgentWhoseFirstStepsRoleNamesNoAppGetsNoSlotInTheBuildOrTheSweep(t *testing.T) {
	t.Parallel()
	const checker claim.Role = "checker"
	p := &switchedPlan{}
	g := newRig(t, nil,
		withProjectTokensOf(refusingOwnerTokens{refuse: new(atomic.Bool)}, p.planned),
		withPlanAgents(map[claim.Agent]claim.Role{"implementer": claim.RoleImplementer, "checker": checker, "checker-2": checker}))
	loc := g.spawn(testSpec(t, deploymentImplementer, claim.RoleImplementer, testTree))
	name := loc.Sandbox.Name
	built := templateRoles(g.sandbox(name))
	if !slices.Equal(built, claim.Roles) {
		t.Errorf("the pod's template binds the slots %v, want %v: no slot of an agent whose first step's role names no App", built, claim.Roles)
	}
	for _, slot := range []claim.Role{checker, "checker-2"} {
		if g.secret(roleSecretName(name, slot)) != nil {
			t.Errorf("the Sandbox owns a Secret for the slot %s, whose agent's first step's role names no App", slot)
		}
	}
	for sweep := 1; sweep <= 2; sweep++ {
		if drifted := slotsDriftOf(t, g.ctx, g.r, testTree, loc.Sandbox.PodUID); len(drifted) > 0 {
			t.Errorf("PodSlotsDrift at sweep %d = %q, want nothing: the sweep reads the slots the build makes", sweep, drifted)
		}
	}
	p.defines.Store(true)
	want := "slots " + runtime.JoinRoles(built) + ", now " + runtime.JoinRoles(append(slices.Clone(claim.Roles), checker, "checker-2"))
	if drifted := slotsDriftOf(t, g.ctx, g.r, testTree, loc.Sandbox.PodUID); !slices.Equal(drifted, []string{want}) {
		t.Errorf("PodSlotsDrift once the plan defines the checker = %q, want %q", drifted, []string{want})
	}
}

// The launch of a claim whose role names no App is refused, naming that role: a keyed agent's claim
// at a step of the checker, which no plan in force defines, launched into the reviewer slot of a
// new pod. The build's rule for a stored claim that can never start (gitHubBundles) is never the
// launching claim's, whose process would otherwise start as the checker holding the review App's
// lease. The refusal is the reviewer slot's own for the claim alone, and where the store holds
// that claim and the plan that moved its key to the checker's step (keyedReviewerAtADroppedStep):
// that plan gives the reviewer's name no named slot, so the slot stays the reviewer's own, which
// is built for the role its launching claim launches as.
func TestALaunchOfAClaimWhoseRoleNamesNoAppIsRefusedNamingTheRole(t *testing.T) {
	t.Parallel()
	const checker claim.Role = "checker"
	for _, keyed := range []bool{false, true} {
		name := "the claim alone"
		if keyed {
			name = "the claim stored as a key's at the checker's step, under its plan"
		}
		t.Run(name, func(t *testing.T) {
			reviewer, err := claim.NewToken(testProject, testTree, claim.RoleReviewer)
			if err != nil {
				t.Fatal(err)
			}
			g := droppedCheckerRig(t, keyed)
			g.launcher(reviewer)
			_, err = g.r.Spawn(g.ctx, testSpec(t, reviewer, checker, testTree))
			if want := "write the github credential for reviewer: the role checker is none of Legion's"; err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("Spawn of %s as the checker = %v, want it refused at the reviewer's own slot, naming the role checker: %q", reviewer, err, want)
			}
			if secret := g.secret(roleSecretName(SandboxName(reviewer), claim.RoleReviewer)); secret != nil {
				owner := string(secret.Data[GitHubDefaultKey])
				t.Errorf("the refused launch wrote the Secret %s, its %s hosts.yml holding %q", secret.Name, owner, hostsTokens(t, secret, owner)[owner])
			}
			if got := commandsOf(g.sent(reviewer)); got != "" {
				t.Errorf("the refused launch sent the reviewer's launcher %q, want nothing", got)
			}
		})
	}
}

// A refresh passes over the slot of a claim whose role names no App — a stored claim of the
// checker, which the issue's plan stopped defining after the pod was built — and re-mints the slots
// of the plan's agents whose role does name an App, implementer-2, whose first step is the
// implementer, among them. The checker's slot keeps the lease its build wrote, no refresh failure
// is logged, and implementer and implementer-2 take the newer lease.
func TestTheRefreshPassesOverADroppedRolesClaimAndRefreshesAPlanAgentsClaim(t *testing.T) {
	t.Parallel()
	const checker claim.Role = "checker"
	first, second := "first", "second"
	tokens := generationTokens{refusingOwnerTokens: refusingOwnerTokens{refuse: new(atomic.Bool)}}
	tokens.lease.Store(&first)
	p := &switchedPlan{}
	p.defines.Store(true)
	g := newRig(t, nil,
		withProjectTokensOf(&tokens, p.planned),
		withPlanAgents(map[claim.Agent]claim.Role{"checker": checker, "implementer-2": claim.RoleImplementer}))
	checkerToken, err := claim.NewToken(testProject, testTree, checker)
	if err != nil {
		t.Fatal(err)
	}
	loc := g.spawn(checkerSpec(t, checkerToken))
	name := loc.Sandbox.Name
	if planned := SandboxName(secondImplementer); planned != name {
		t.Fatalf("implementer-2's claim names the Sandbox %s, want the checker's %s: the case's premise", planned, name)
	}
	g.store.mu.Lock()
	g.store.claims = append(g.store.claims,
		supervise.Claim{Token: checkerToken, Project: testProject, Issue: testTree, Role: checker, Generation: 1},
		supervise.Claim{Token: secondImplementer, Project: testProject, Issue: testTree, Role: claim.RoleImplementer, Generation: 1})
	g.store.mu.Unlock()

	holds := func(slot claim.Role) string {
		t.Helper()
		return slotHostsToken(t, g, name, slot)
	}
	implement := func(lease string) string { return "ghs_" + string(appauth.Implement) + "_" + lease + "_sjawhar" }
	for _, slot := range []claim.Role{checker, "implementer-2", claim.RoleImplementer} {
		if got := holds(slot); got != implement(first) {
			t.Fatalf("the build wrote %q into the %s slot, want the implement App's %q: the case's premise", got, slot, implement(first))
		}
	}

	p.defines.Store(false)
	g.store.plan(testTree, map[claim.Agent]claim.Role{"implementer-2": claim.RoleImplementer})
	logs := &logtest.Buffer{}
	restarted := secondRuntime(t, g, func(o *Options) {
		*o = g.opts
		o.Log = slog.New(slog.NewTextHandler(logs, nil))
		withProjectTokensOf(&tokens, p.planned)(g, o)
	})()

	tokens.lease.Store(&second)
	restarted.refreshGitHubCredentials(g.ctx)

	if failed := linesHolding(logs.String(), "github credential refresh failed"); len(failed) > 0 {
		t.Errorf("the tick logged %q, want no refresh refused for the dropped role", failed)
	}
	if got := holds(checker); got != implement(first) {
		t.Errorf("the tick left %q in the checker's slot, want the lease its build wrote, %q", got, implement(first))
	}
	for _, slot := range []claim.Role{"implementer-2", claim.RoleImplementer} {
		if got := holds(slot); got != implement(second) {
			t.Errorf("the tick left %q in the %s slot, want the implement App's re-minted %q", got, slot, implement(second))
		}
	}
}

// A launch of a claim whose role names no App into a pod the launch keeps is refused before any
// child starts: a pod built while no plan defined the checker lacks that role (runtime.PodLacks,
// told apart from a slot the pod was not yet built with), and a kept pod built while the issue's
// plan defined the checker, then the daemon restarted after the plan stopped defining it, reads the
// App of the role as it writes the slot's credential, which the credential refuses
// (writeLaunchCredential), whether or not the launcher waits for that credential. Each row has its
// control: the same launch of a role that names an App, which starts in the same pod, so no
// refusal is the rig's own. Each row runs again for the reviewer's slot, where the store holds the
// reviewer's claim as a key's at the checker's step and the plan that moved that key there
// (keyedReviewerAtADroppedStep).
func TestALaunchOfAClaimWhoseRoleNamesNoAppIntoAKeptPodIsRefusedBeforeAnyStart(t *testing.T) {
	t.Parallel()
	const checker claim.Role = "checker"
	for _, keyed := range []bool{false, true} {
		name := "a pod built while no plan defined the checker lacks the role"
		if keyed {
			name += " of the reviewer's claim, stored as a key's at the checker's step under its plan"
		}
		t.Run(name, func(t *testing.T) {
			reviewer, err := claim.NewToken(testProject, testTree, claim.RoleReviewer)
			if err != nil {
				t.Fatal(err)
			}
			g := droppedCheckerRig(t, keyed)
			kept := g.spawn(testSpec(t, deploymentImplementer, claim.RoleImplementer, testTree))
			g.launcher(reviewer)
			_, err = g.r.Spawn(g.ctx, testSpec(t, reviewer, checker, testTree))
			if err == nil || !strings.Contains(err.Error(), "was built without checker, the role of its step") {
				t.Fatalf("Spawn of %s as the checker into the kept pod = %v, want it refused because the pod lacks the checker", reviewer, err)
			}
			if got := commandsOf(g.sent(reviewer)); got != "" {
				t.Fatalf("the refused launch sent the reviewer's launcher %q, want nothing", got)
			}
			loc, err := g.r.Spawn(g.ctx, testSpec(t, reviewer, claim.RoleReviewer, testTree))
			if err != nil || loc.Sandbox == nil || loc.Sandbox.PodUID != kept.Sandbox.PodUID {
				t.Fatalf("the control, Spawn of %s as the reviewer = %+v, %v, want it started in the kept pod %s", reviewer, loc.Sandbox, err, kept.Sandbox.PodUID)
			}
			if got := commandsOf(g.sent(reviewer)); got != "start 1" {
				t.Errorf("the control sent the reviewer's launcher %q, want start 1", got)
			}
		})
	}
	const noAppRefusal = "write its slot's github credential: the role checker is none of Legion's"
	for _, keyed := range []bool{false, true} {
		for _, tc := range []struct {
			name    string
			defines bool
			waits   bool
			refusal string
		}{
			{name: "the launcher waiting for no credential, the checker dropped", refusal: noAppRefusal},
			{name: "its control, the checker still defined, the launcher waiting for no credential", defines: true},
			{name: "the launcher waiting for its credential, the checker dropped", waits: true, refusal: noAppRefusal},
			{name: "its control, the checker still defined, the launcher waiting for its credential", defines: true, waits: true},
		} {
			name := tc.name
			if keyed {
				name += ", for the reviewer's claim stored as a key's at the checker's step under its plan"
			}
			t.Run(name, func(t *testing.T) {
				p := &switchedPlan{}
				p.defines.Store(true)
				agent := checker
				options := []rigOption{withProjectTokensOf(refusingOwnerTokens{refuse: new(atomic.Bool)}, p.planned)}
				if keyed {
					agent = claim.RoleReviewer
					options = append(options, keyedReviewerAtADroppedStep(t))
				} else {
					options = append(options, withPlanAgents(map[claim.Agent]claim.Role{"checker": checker}))
				}
				token, err := claim.NewToken(testProject, testTree, agent)
				if err != nil {
					t.Fatal(err)
				}
				g := newRig(t, nil, options...)
				loc := g.spawn(checkerSpec(t, token))
				p.defines.Store(tc.defines)
				restarted := secondRuntime(t, g, func(o *Options) {
					*o = g.opts
					withProjectTokensOf(refusingOwnerTokens{refuse: new(atomic.Bool)}, p.planned)(g, o)
				})()
				launcher := redialWaiting(t, g, token, 0, false, tc.waits)
				again, err := restarted.Spawn(g.ctx, nextGeneration(checkerSpec(t, token), 2))
				if tc.refusal == "" {
					if err != nil || again.Sandbox == nil || again.Sandbox.PodUID != loc.Sandbox.PodUID {
						t.Fatalf("Spawn of generation 2 as the checker = %+v, %v, want it started in the kept pod %s", again.Sandbox, err, loc.Sandbox.PodUID)
					}
					if got := launcher.commands(); got != "start 2" {
						t.Errorf("the launcher of %s received %q, want start 2", token, got)
					}
					return
				}
				if err == nil || !strings.Contains(err.Error(), tc.refusal) {
					t.Fatalf("Spawn of generation 2 as the checker = %v, want it refused with %q", err, tc.refusal)
				}
				if got := launcher.commands(); got != "" {
					t.Errorf("the refused launch sent the launcher of %s %q, want nothing", token, got)
				}
			})
		}
	}
}

// A launch whose role names no App builds the pod with the slots of the roles that do, not a slot
// of its own role: a build that minted that slot would fail, and the issue would keep no pod for
// its other roles. The rig's launcher answers for the claim, so the spawn returns; in production
// the launch finds no launcher of its own and waits for a launcher the pod lacks.
func TestALaunchOfADroppedRoleBuildsThePodWithoutItsOwnSlot(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withProjectTokens(refusingOwnerTokens{refuse: new(atomic.Bool)}))
	dropped := claim.Token("legion-legion-legion-208-auditor")
	loc := g.spawn(testSpec(t, dropped, "auditor", testTree))
	pod := g.pod(loc.Sandbox.Name)
	if pod == nil {
		t.Fatalf("the launch of a dropped role built no pod %s", loc.Sandbox.Name)
	}
	if got := builtRoles(pod.Spec); slices.Contains(got, "auditor") {
		t.Errorf("the pod's slots = %v, want no auditor slot: its role names no App", got)
	}
}

// A plan agent's slot that the launching claim runs in holds the App of the agent's first step, not
// the claim's role, when that role names no App: builtSlotBundle builds the holder's role's bundle
// only where that role names an App, so the build does not fail minting it.
func TestABuiltSlotAppOfALaunchingPlanSlotWithNoAppRoleUsesTheAgentsFirstStep(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withProjectTokens(refusingOwnerTokens{refuse: new(atomic.Bool)}))
	g.store.plan(testTree, map[claim.Agent]claim.Role{"implementer-2": claim.RoleImplementer})
	loc := g.spawn(testSpec(t, claim.Token("legion-legion-legion-208-implementer-2"), "auditor", testTree))
	name := loc.Sandbox.Name
	if got, want := slotHostsToken(t, g, name, "implementer-2"), slotHostsToken(t, g, name, claim.RoleImplementer); got != want {
		t.Errorf("the implementer-2 slot holds %q, want the implement App's %q, its agent's first step", got, want)
	}
}
