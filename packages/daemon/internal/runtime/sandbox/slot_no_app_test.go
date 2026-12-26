package sandbox

import (
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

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
	logs := &lockedLog{}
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
	if err := restarted.Stop(g.ctx, loc); err != nil {
		t.Fatal(err)
	}
	if got, want := launcher.commands(), fmt.Sprintf("stop %d", loc.Sandbox.Generation); got != want {
		t.Errorf("dropped role's launcher received %q, want %q", got, want)
	}
}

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
	logs := &lockedLog{}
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
