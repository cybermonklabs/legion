package sandbox

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/bootprobe"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// deploymentImplementer is the implementer of the rig's issue, LEGION-208.
var deploymentImplementer = claim.Token("legion-legion-legion-208-implementer")

// deploymentRig is the sandbox rig of a deployment that defines two roles of its own, the
// checker acting as the implement App and the critic as the review App, with the daemon's own gh
// answers built over that map (withProjectTokens reads Options.RoleApps, so the rig sets the
// map first).
func deploymentRig(t *testing.T) *rig {
	t.Helper()
	return newRig(t, nil,
		withOptions(func(o *Options) {
			o.RoleApps.Deployed = appauth.DeploymentApps{"checker": appauth.Implement, "critic": appauth.Review}
		}),
		withProjectTokens(refusingOwnerTokens{refuse: new(atomic.Bool)}))
}

// The reviewer's stored role is no longer configured. Building the implementer's pod should
// use the reviewer's own App for that slot. A later refresh must skip it without a warning.
func TestABuildWritesTheSlotOfAClaimWhoseRoleNamesNoAppAsOneNoClaimRunsIn(t *testing.T) {
	t.Parallel()
	const checker claim.Role = "checker"
	reviewer := claim.Token("legion-legion-legion-208-reviewer")
	first, second := "first", "second"
	tokens := generationTokens{refusingOwnerTokens: refusingOwnerTokens{refuse: new(atomic.Bool)}}
	tokens.lease.Store(&first)
	logs := &lockedLog{}
	g := newRig(t, nil,
		withOptions(func(o *Options) {
			o.RoleApps.Deployed = appauth.DeploymentApps{"critic": appauth.Review}
			o.Log = slog.New(slog.NewTextHandler(logs, nil))
		}),
		withProjectTokens(&tokens))
	g.store.mu.Lock()
	g.store.claims = append(g.store.claims, supervise.Claim{Token: reviewer, Issue: testTree, Role: checker, Generation: 1})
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
}

type generationTokens struct {
	refusingOwnerTokens
	lease atomic.Pointer[string]
}

func (g *generationTokens) Token(_ context.Context, app appauth.AppRole, owner string) (appauth.Lease, error) {
	return appauth.Lease{Token: "ghs_" + string(app) + "_" + *g.lease.Load() + "_" + owner, ExpiresAt: staticCredentialExpiry}, nil
}

// The runtime holds the roles of its deployment (Options.RoleApps.Deployed) as a field of its own, in
// the order of an issue's roles (Legion's six, then the deployment's by name, whatever order the
// map gives), and the image probe is told an overlay of a role the deployment defines: the role's
// own (role_config_files), and an arm's whose experiment names no roles, which reaches every issue
// role, the deployment's among them, as the `memory` block's arm does. Two runtimes built in one
// process each keep their own list, so no package variable holds it.
func TestTheRuntimeTakesADeploymentRolesOverlays(t *testing.T) {
	t.Parallel()
	deployed := appauth.DeploymentApps{"critic": appauth.Review, "checker": appauth.Review}
	wantRoles := []claim.Role{"architect", "planner", "implementer", "tester", "reviewer", "merger", "checker", "critic"}
	for _, tc := range []struct {
		name     string
		own      map[claim.Role][]string
		variants []runtime.Variant
		want     []string
	}{
		{"a role of roles with its own role_config_files", map[claim.Role][]string{"checker": {"/etc/checker.yml"}}, nil,
			[]string{"checker=/etc/checker.yml"}},
		{"an arm with config_files and no roles", nil,
			[]runtime.Variant{{Experiment: "memory", Name: "on", ConfigFiles: []string{"/etc/memory.yml"}, ConfigFilesField: "projects.DEMO.memory.config_files", MemoryBlock: true}},
			[]string{"architect=/etc/memory.yml", "planner=/etc/memory.yml", "implementer=/etc/memory.yml", "tester=/etc/memory.yml",
				"reviewer=/etc/memory.yml", "merger=/etc/memory.yml", "checker=/etc/memory.yml", "critic=/etc/memory.yml"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts := testOptions()
			opts.RoleApps.Deployed = deployed
			opts.RoleConfigFiles = tc.own
			opts.ExperimentVariants = tc.variants
			r, err := configure(opts)
			if err != nil {
				t.Fatalf("configure = %v, want no error", err)
			}
			if !slices.Equal(r.issueRoles, wantRoles) {
				t.Errorf("the runtime's issue roles = %v, want %v", r.issueRoles, wantRoles)
			}
			command := containerNamed(t, r.probeManifest("legion-probe", ImageProbe{Contract: 5, RoleReferences: testRoleReferences}, time.Time{}).Spec.PodTemplate.Spec, probeContainer).Command
			var values []string
			for i, word := range command[:len(command)-1] {
				if word == bootprobe.RoleConfigFilesFlag {
					values = append(values, command[i+1])
				}
			}
			if !slices.Equal(values, tc.want) {
				t.Errorf("the probe's %s values = %q, want %q", bootprobe.RoleConfigFilesFlag, values, tc.want)
			}
		})
	}

	a, err := configure(func() Options { o := testOptions(); o.RoleApps.Deployed = deployed; return o }())
	if err != nil {
		t.Fatal(err)
	}
	b, err := configure(testOptions())
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(a.launcherRoles(), "checker") {
		t.Errorf("after a second runtime without the checker was built, the first runtime's roles = %v, want the checker among them", a.launcherRoles())
	}
	if slices.Contains(b.launcherRoles(), "checker") {
		t.Errorf("a runtime whose deployment defines no role has the roles %v, want no checker", b.launcherRoles())
	}
}

// The first launch of a role of an issue makes a pod that runs every role of the runtime: its
// launcher runs one --role for each of Legion's six and then each role of the deployment by name,
// and the Sandbox owns a role Secret for each of the eight, each holding the gh files of the App
// its role acts as (the render path writeLauncherSecrets, gitHubBundles, GitHubCredential,
// AppRoleFor).
func TestANewIssuePodBindsEachRoleOfTheDeploymentWithItsApp(t *testing.T) {
	t.Parallel()
	g := deploymentRig(t)
	loc := g.spawn(testSpec(t, deploymentImplementer, claim.RoleImplementer, testTree))
	name := loc.Sandbox.Name

	every := []string{"architect", "planner", "implementer", "tester", "reviewer", "merger", "checker", "critic"}
	command := containerNamed(t, g.pod(name).Spec, runtime.IssuePodContainer).Command
	var launched []string
	for i, word := range command[:len(command)-1] {
		if word == "--role" {
			launched = append(launched, command[i+1])
		}
	}
	if !slices.Equal(launched, every) {
		t.Errorf("the launcher's --role values = %q, want %q", launched, every)
	}

	var want, owned []string
	for _, role := range every {
		want = append(want, name+"-"+role+"-boot")
	}
	secrets, err := g.kube.CoreV1().Secrets(testNamespace).List(g.ctx, metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	uid := g.sandbox(name).UID
	for _, secret := range secrets.Items {
		if _, launcher := secret.Data[LauncherTokenFile]; launcher && slices.ContainsFunc(secret.OwnerReferences, func(o metav1.OwnerReference) bool { return o.UID == uid }) {
			owned = append(owned, secret.Name)
		}
	}
	slices.Sort(want)
	slices.Sort(owned)
	if !slices.Equal(owned, want) {
		t.Errorf("the Sandbox owns the role Secrets %q, want the eight %q", owned, want)
	}

	for role, prefix := range map[claim.Role]string{"checker": "ghs_implement_", "critic": "ghs_review_"} {
		secret := g.secret(roleSecretName(name, role))
		if secret == nil {
			continue
		}
		owner := string(secret.Data[GitHubDefaultKey])
		token, err := ghconfig.TokenFromHosts(secret.Data[GitHubHostsKey(owner)])
		if err != nil || !strings.HasPrefix(token, prefix) {
			t.Errorf("the %s Secret's %s hosts.yml holds %q (%v), want a token that begins %s", role, owner, token, err, prefix)
		}
	}
}

// The launcher of a role of the deployment is accepted on its issue's pod as one of Legion's is,
// and a role neither Legion, the deployment nor the issue's plan defines is refused.
func TestALauncherOfADeploymentRoleIsAccepted(t *testing.T) {
	t.Parallel()
	g := deploymentRig(t)
	loc := g.spawn(testSpec(t, deploymentImplementer, claim.RoleImplementer, testTree))
	name := loc.Sandbox.Name
	secret := g.secret(roleSecretName(name, "checker"))
	if secret == nil {
		t.Fatalf("the pod has no checker Secret")
	}
	accept := g.r.LauncherResolver()
	hello := shimwire.LauncherHello{Token: string(secret.Data[LauncherTokenFile]), Sandbox: name, Role: "checker", PodUID: loc.Sandbox.PodUID, LauncherID: "l-checker"}
	if handler, _, reason := accept(hello); handler == nil {
		t.Errorf("the checker's launcher was refused: %s", reason)
	}
	ghost := hello
	ghost.Role = "ghost"
	if handler, _, reason := accept(ghost); handler != nil || reason != "launcher role is not one of its pod's roles" {
		t.Errorf("a launcher of ghost = %v, %q; want the refusal %q", handler != nil, reason, "launcher role is not one of its pod's roles")
	}
}

func TestALauncherOfADroppedRoleCanReconnectAndStop(t *testing.T) {
	t.Parallel()
	g := deploymentRig(t)
	const checker claim.Role = "checker"
	token, err := claim.NewToken(testProject, testTree, checker)
	if err != nil {
		t.Fatal(err)
	}
	loc := g.spawn(testSpec(t, token, checker, testTree))
	logs := &lockedLog{}
	restarted := secondRuntime(t, g, func(o *Options) {
		*o = g.opts
		o.RoleApps.Deployed = appauth.DeploymentApps{"critic": appauth.Review}
		o.Log = slog.New(slog.NewTextHandler(logs, nil))
		withProjectTokens(refusingOwnerTokens{refuse: new(atomic.Bool)})(g, o)
	})()
	if slices.Contains(restarted.issueRoles, checker) {
		t.Fatal("checker is still configured after restart")
	}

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

// A line of a pod's log that a role of the deployment wrote is that role's, never the launcher's
// own, and the bound of a launch counts the calls of every role of the runtime's issue pods: a
// runtime with one role more than Legion's six has a bound longer by that role's calls.
func TestAPodsLogAndBoundCountItsDeploymentsRoles(t *testing.T) {
	t.Parallel()
	roles := append(slices.Clone(claim.Roles), "checker")
	if got := containerLines("checker: a\nlauncher: b\n", 10, roles); got != "launcher: b" {
		t.Errorf("the launcher's own lines = %q, want %q", got, "launcher: b")
	}
	plain, err := configure(testOptions())
	if err != nil {
		t.Fatal(err)
	}
	deployed := testOptions()
	deployed.RoleApps.Deployed = appauth.DeploymentApps{"checker": appauth.Review}
	withChecker, err := configure(deployed)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := withChecker.LaunchBound()-plain.LaunchBound(), 4*time.Minute+30*time.Second; got != want {
		t.Errorf("the checker's runtime's launch bound exceeds the plain runtime's by %s, want %s (one role's 9 calls at 30 s each)", got, want)
	}
}

// An operator's pod volume may not take the name of a volume Legion gives a role of the
// deployment, as it may not take one of Legion's own roles': the role's launcher volume in the
// pod would collide with it.
func TestAnOperatorVolumeMayNotTakeADeploymentRolesVolumeName(t *testing.T) {
	t.Parallel()
	pod := Pod{Volumes: []corev1.Volume{{Name: "launcher-checker", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}}}}
	want := "runtime.kubernetes.pod.volumes[0].name launcher-checker is a volume Legion puts in every pod"
	if err := CheckPod(pod, append(slices.Clone(claim.Roles), "checker"), nil, testOptions().Tools, nil, nil, ompsessions.Store{}, NoExchange); err == nil || err.Error() != want {
		t.Errorf("CheckPod with the checker among the roles = %v, want %q", err, want)
	}
	if err := CheckPod(pod, claim.Roles, nil, testOptions().Tools, nil, nil, ompsessions.Store{}, NoExchange); err != nil {
		t.Errorf("CheckPod with no checker among the roles = %v, want no refusal", err)
	}
}

// The launcher credential a runtime holds for a role's Secret goes with its Sandbox: the
// credential of a role of the deployment, as each of Legion's roles' does, and the credential of a
// role the deployment dropped since the Sandbox's pod was built, which its stored template still
// names (forgetLauncherCredentials over sandboxRoles). No deleted Sandbox's role keeps a
// credential cached. The control is the forget over the runtime's configured roles alone, which
// keeps the dropped role's.
func TestTheLauncherCredentialOfADeploymentRoleIsForgottenWithItsSandbox(t *testing.T) {
	t.Parallel()
	opts := testOptions()
	opts.RoleApps.Deployed = appauth.DeploymentApps{"checker": appauth.Review}
	r, err := configure(opts)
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

// The release of an idle pod whose Sandbox keeps its volume deletes the Secrets the Sandbox owns,
// the role Secret of each role of the deployment among them, as it deletes each of Legion's: each
// holds a launcher token and the gh files of its App, which no pod reads once the pod is gone
// (deleteIssueSecrets over Runtime.issueRoles). The control is the same release with the loop over
// Legion's six alone, which leaves the checker's and the critic's Secrets behind.
func TestTheReleaseOfAKeptVolumeDeletesEachDeploymentRolesSecret(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil,
		withOptions(func(o *Options) {
			o.RoleApps.Deployed = appauth.DeploymentApps{"checker": appauth.Implement, "critic": appauth.Review}
			keptVolumes(SandboxMicroVM)(o)
		}),
		withProjectTokens(refusingOwnerTokens{refuse: new(atomic.Bool)}))
	g.spawn(childSpec(t))
	name := SandboxName(childToken)
	secrets := []string{secretName(name)}
	for _, role := range append(slices.Clone(claim.Roles), "checker", "critic") {
		secrets = append(secrets, roleSecretName(name, role))
	}
	for _, secret := range secrets {
		if g.secret(secret) == nil {
			t.Fatalf("the running pod's Sandbox has no Secret %s", secret)
		}
	}
	if released, err := g.r.ReleaseIssue(g.ctx, childIssue, testTree, authorized, nil); err != nil || !released {
		t.Fatalf("ReleaseIssue = %t, %v; want the running kept Sandbox released", released, err)
	}
	if s := g.sandbox(name); s == nil || !ownsKeptVolume(s) {
		t.Fatalf("after the release the issue's Sandbox is %+v, want it kept with its volume", s)
	}
	for _, secret := range secrets {
		if g.secret(secret) != nil {
			t.Errorf("the release left the Secret %s, want each Secret of the Sandbox deleted", secret)
		}
	}
}

// The release of a kept volume deletes the role Secret of each role the Sandbox's pod was built
// with, a role the deployment no longer defines among them: a daemon that restarted with settings
// that dropped the checker releases a pod built while the checker was defined, and the checker's
// Secret, which holds its launcher token and the gh files of its App, goes with the others
// (deleteIssueSecrets over the stored template's roles, builtRoles, as well as Runtime.issueRoles).
// The control is the loop over the runtime's roles alone, which leaves the checker's Secret behind.
func TestTheReleaseOfAKeptVolumeDeletesTheSecretOfARoleTheDeploymentLost(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil,
		withOptions(func(o *Options) {
			o.RoleApps.Deployed = appauth.DeploymentApps{"checker": appauth.Implement, "critic": appauth.Review}
			keptVolumes(SandboxMicroVM)(o)
		}),
		withProjectTokens(refusingOwnerTokens{refuse: new(atomic.Bool)}))
	g.spawn(childSpec(t))
	name := SandboxName(childToken)
	checker := roleSecretName(name, "checker")
	if g.secret(checker) == nil {
		t.Fatalf("the running pod's Sandbox has no Secret %s", checker)
	}
	restarted := secondRuntime(t, g, func(o *Options) {
		*o = g.opts
		o.RoleApps.Deployed = appauth.DeploymentApps{"critic": appauth.Review}
	})()
	if slices.Contains(restarted.issueRoles, "checker") {
		t.Fatalf("the restarted runtime's issue roles %v hold the checker, want it gone with the setting", restarted.issueRoles)
	}

	if released, err := restarted.ReleaseIssue(g.ctx, childIssue, testTree, authorized, nil); err != nil || !released {
		t.Fatalf("ReleaseIssue = %t, %v; want the running kept Sandbox released", released, err)
	}

	if s := g.sandbox(name); s == nil || !ownsKeptVolume(s) {
		t.Fatalf("after the release the issue's Sandbox is %+v, want it kept with its volume", s)
	}
	if g.secret(checker) != nil {
		t.Errorf("the release left the Secret %s of the checker, a role the pod was built with, want it deleted", checker)
	}
}

// A launch that replaces an issue pod deletes the role Secret of each role the old pod was built
// with that the new pod is not, a role the deployment dropped since (deleteRoleSecrets): the new
// template no longer names that role, so no later release of the Sandbox could find the Secret,
// which holds the role's launcher token and a copy of its App's token. Here the daemon restarted
// without the checker, and the tester's Secret is gone, so the next launch holds the pod unbound
// (launcherBound) and replaces it. The control is the replacement without that delete, which
// leaves the checker's Secret behind.
func TestAReplacementDeletesTheSecretOfARoleTheDeploymentDropped(t *testing.T) {
	t.Parallel()
	g := deploymentRig(t)
	loc := g.spawn(testSpec(t, deploymentImplementer, claim.RoleImplementer, testTree))
	name := loc.Sandbox.Name
	checker := roleSecretName(name, "checker")
	if g.secret(checker) == nil {
		t.Fatalf("the running pod's Sandbox has no Secret %s", checker)
	}
	restarted := secondRuntime(t, g, func(o *Options) {
		*o = g.opts
		o.RoleApps.Deployed = appauth.DeploymentApps{"critic": appauth.Review}
		withProjectTokens(refusingOwnerTokens{refuse: new(atomic.Bool)})(g, o)
	})()
	if slices.Contains(restarted.issueRoles, "checker") {
		t.Fatalf("the restarted runtime's issue roles %v hold the checker, want it gone with the setting", restarted.issueRoles)
	}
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
	if g.secret(checker) != nil {
		t.Errorf("the replacement left the Secret %s of the checker, a role the new pod is not built with, want it deleted", checker)
	}
	if g.secret(roleSecretName(name, "critic")) == nil {
		t.Errorf("the replacement deleted the Secret of the critic, a role the new pod runs")
	}
}

// A launch whose role the deployment does not define builds the pod with the slots of the roles the
// deployment does define, not a slot of its own role: a build that minted that slot would fail (its
// role names no App), and the issue would keep no pod for its other roles. The rig's launcher
// answers for the claim, so the spawn returns; in production the launch finds no launcher of its
// own and waits for a launcher the pod lacks.
func TestALaunchOfADroppedRoleBuildsThePodWithoutItsOwnSlot(t *testing.T) {
	t.Parallel()
	g := deploymentRig(t)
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
// the claim's role, when that role names no App (a role the deployment does not define):
// builtSlotBundle builds the holder's role's bundle only where that role names an App, so the build
// does not fail minting it.
func TestABuiltSlotAppOfALaunchingPlanSlotWithNoAppRoleUsesTheAgentsFirstStep(t *testing.T) {
	t.Parallel()
	g := deploymentRig(t)
	g.store.plan(testTree, map[claim.Agent]claim.Role{"implementer-2": claim.RoleImplementer})
	loc := g.spawn(testSpec(t, claim.Token("legion-legion-legion-208-implementer-2"), "auditor", testTree))
	name := loc.Sandbox.Name
	if got, want := slotHostsToken(t, g, name, "implementer-2"), slotHostsToken(t, g, name, claim.RoleImplementer); got != want {
		t.Errorf("the implementer-2 slot holds %q, want the implement App's %q, its agent's first step", got, want)
	}
}
