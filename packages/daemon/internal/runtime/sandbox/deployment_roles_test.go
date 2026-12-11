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
	"time"

	"github.com/jackc/pgx/v5"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/bootprobe"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// deploymentImplementer is the implementer of the rig's issue, LEGION-208.
var deploymentImplementer = claim.Token("legion-legion-legion-208-implementer")

// deploymentRig is the sandbox rig of a deployment that defines two roles of its own, the
// checker acting as the implement App and the critic as the review App, with the daemon's own gh
// answers built over that map (withProjectTokens reads Options.DeploymentApps, so the rig sets the
// map first), then options.
func deploymentRig(t *testing.T, options ...rigOption) *rig {
	t.Helper()
	return newRig(t, nil, append([]rigOption{
		withOptions(func(o *Options) {
			o.DeploymentApps = appauth.DeploymentApps{"checker": appauth.Implement, "critic": appauth.Review}
		}),
		withProjectTokens(refusingOwnerTokens{refuse: new(atomic.Bool)}),
	}, options...)...)
}

// keyedReviewerAtADroppedStep stores, in a migrated database of the rig's issue, a configured
// role's slot whose keyed claim is at a step of the checker, a role the deployment drops. Key k's
// first step was the reviewer's, so k took the name reviewer. A later version removed that task
// and gave k a step of the checker, and k kept its name. A new implementation key took
// implementer-2, since a retired key holds implementer. The reviewer's claim holds k's session at
// the checker's step. The rig option it answers has the runtime read the plan's agents
// (Store.PlanAgents, through storedPlanSlots) and the claims that hold its pods' slots
// (Store.IssuesClaims, slotHolders) from that database, as the daemon reads them. The store's
// selector gives the retained name reviewer no named slot: it is the reviewer's own claim identity
// (pods.ClaimNameReserved), and agentSlots keeps a runtime role's name for that role's slot as well.
func keyedReviewerAtADroppedStep(t *testing.T) rigOption {
	t.Helper()
	st := keptPodStore(t)
	records := record.NewStore()
	ctx := t.Context()
	architect, err := claim.NewToken(testProject, testTree, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	reviewer, err := claim.NewToken(testProject, testTree, claim.RoleReviewer)
	if err != nil {
		t.Fatal(err)
	}
	version := record.PlanVersion{Issue: testTree, Generation: 1, Version: 1, ArtifactID: "plan-artifact",
		Source: record.PlanSourceOwner, GivenBy: architect, GivenAt: rigNow}
	var check record.PlanStep
	if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		review := record.PlanTask{Issue: testTree, Generation: 1, Task: "review", PlanVersion: 1,
			BlockText: "Review it.", State: record.TaskWaiting}
		earlier := record.NameAgents(nil, nil, nil, []record.PlanStep{
			{Issue: testTree, Generation: 1, Task: review.Task, Position: 1, Role: "reviewer", Type: "review", AgentKey: "k"},
			{Issue: testTree, Generation: 1, Task: review.Task, Position: 2, Role: "implementer", Type: "implementation", AgentKey: "retired"},
		})
		if err := records.PutPlan(ctx, tx, version, []record.PlanTask{review}, earlier); err != nil {
			return err
		}
		held, err := records.KeyNames(ctx, tx, testTree)
		if err != nil {
			return err
		}
		if err := records.DeleteTasks(ctx, tx, testTree, 1, []string{review.Task}); err != nil {
			return err
		}
		next := record.NameAgents(nil, held, nil, []record.PlanStep{
			{Issue: testTree, Generation: 1, Task: "check", Position: 1, Role: "checker", Type: "testing", AgentKey: "k"},
			{Issue: testTree, Generation: 1, Task: "work", Position: 1, Role: "implementer", Type: "implementation", AgentKey: "work"},
		})
		if next[0].Agent != "reviewer" || next[1].Agent != "implementer-2" {
			t.Fatalf("retained/fresh names = %s/%s, want reviewer/implementer-2", next[0].Agent, next[1].Agent)
		}
		check = next[0]
		version.Version = 2
		return records.PutPlan(ctx, tx, version, []record.PlanTask{
			{Issue: testTree, Generation: 1, Task: "check", PlanVersion: 2, BlockText: "Check it.", State: record.TaskWaiting},
			{Issue: testTree, Generation: 1, Task: "work", PlanVersion: 2, BlockText: "Implement it.", State: record.TaskWaiting},
		}, next)
	}); err != nil {
		t.Fatalf("store the keyed plan: %v", err)
	}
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

// The reviewer's stored role is no longer configured. Building the implementer's pod should
// use the reviewer's own App for that slot. A later refresh must skip it without a warning.
// The same build holds where the reviewer's name is a key's, the store holding that key's claim at
// a step of the dropped checker under the plan that moved it there (keyedReviewerAtADroppedStep),
// read as the daemon reads them: the reviewer's slot holds the review App and records no launch,
// the plan's implementer-2 holds the implement App, and the pod builds no checker slot.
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
			o.DeploymentApps = appauth.DeploymentApps{"critic": appauth.Review}
			o.Log = slog.New(slog.NewTextHandler(logs, nil))
		}),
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
		lease := "first"
		tokens := generationTokens{refusingOwnerTokens: refusingOwnerTokens{refuse: new(atomic.Bool)}}
		tokens.lease.Store(&lease)
		g := newRig(t, nil,
			withOptions(func(o *Options) { o.DeploymentApps = appauth.DeploymentApps{"critic": appauth.Review} }),
			withProjectTokens(&tokens),
			keyedReviewerAtADroppedStep(t))
		name := g.spawn(testSpec(t, deploymentImplementer, claim.RoleImplementer, testTree)).Sandbox.Name
		if built, want := templateRoles(g.sandbox(name)), append(slices.Clone(claim.Roles), "critic", "implementer-2"); !slices.Equal(built, want) {
			t.Errorf("the pod's template binds the slots %v, want %v: the reviewer's own slot, the plan's implementer-2 and no checker", built, want)
		}
		if got := slotHostsToken(t, g, name, claim.RoleReviewer); got != initialReview {
			t.Errorf("the build wrote %q into the reviewer slot, want the review App's %q, as into a slot no claim runs in", got, initialReview)
		}
		if launched := g.secret(roleSecretName(name, claim.RoleReviewer)).Annotations[launchedRoleAnnotation]; launched != "" {
			t.Errorf("the reviewer slot's Secret records the launch %q, want none", launched)
		}
		for _, slot := range []claim.Role{claim.RoleImplementer, "implementer-2"} {
			if got := slotHostsToken(t, g, name, slot); got != "ghs_implement_first_sjawhar" {
				t.Errorf("the build wrote %q into the %s slot, want the implement App's lease", got, slot)
			}
		}
		if secret := g.secret(roleSecretName(name, checker)); secret != nil {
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

// The runtime holds the roles of its deployment (Options.DeploymentApps) as a field of its own, in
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
			opts.DeploymentApps = deployed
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

	a, err := configure(func() Options { o := testOptions(); o.DeploymentApps = deployed; return o }())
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
// and a role neither Legion nor the deployment defines is refused.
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
		o.DeploymentApps = appauth.DeploymentApps{"critic": appauth.Review}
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
	deployed.DeploymentApps = appauth.DeploymentApps{"checker": appauth.Review}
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
	opts.DeploymentApps = appauth.DeploymentApps{"checker": appauth.Review}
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
			o.DeploymentApps = appauth.DeploymentApps{"checker": appauth.Implement, "critic": appauth.Review}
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
			o.DeploymentApps = appauth.DeploymentApps{"checker": appauth.Implement, "critic": appauth.Review}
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
		o.DeploymentApps = appauth.DeploymentApps{"critic": appauth.Review}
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
		o.DeploymentApps = appauth.DeploymentApps{"critic": appauth.Review}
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

// An agent of the plan whose first step's role names no App — the checker, which the deployment no
// longer defines, in a plan made while it did — gets no slot: a new pod builds the runtime's roles
// and no checker or checker-2, owns no Secret for either, and the implementer's launch into it
// starts. The update sweep reads the slots from the same rule (agentSlots), so the pod does not
// drift for the two it lacks, sweep after sweep. Once the deployment defines the checker again, the
// sweep reads checker-2 as a slot the pod lacks.
func TestAnAgentWhoseFirstStepsRoleNamesNoAppGetsNoSlotInTheBuildOrTheSweep(t *testing.T) {
	t.Parallel()
	const checker claim.Role = "checker"
	g := newRig(t, nil,
		withOptions(func(o *Options) { o.DeploymentApps = appauth.DeploymentApps{"critic": appauth.Review} }),
		withProjectTokens(refusingOwnerTokens{refuse: new(atomic.Bool)}),
		withPlanAgents(map[claim.Agent]claim.Role{"implementer": claim.RoleImplementer, "checker": checker, "checker-2": checker}))
	loc := g.spawn(testSpec(t, deploymentImplementer, claim.RoleImplementer, testTree))
	name := loc.Sandbox.Name
	built := templateRoles(g.sandbox(name))
	if want := append(slices.Clone(claim.Roles), "critic"); !slices.Equal(built, want) {
		t.Errorf("the pod's template binds the slots %v, want %v: no slot of an agent whose first step's role names no App", built, want)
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
	restarted := secondRuntime(t, g, func(o *Options) {
		*o = g.opts
		o.DeploymentApps = appauth.DeploymentApps{checker: appauth.Implement, "critic": appauth.Review}
		withProjectTokens(refusingOwnerTokens{refuse: new(atomic.Bool)})(g, o)
	})()
	want := "slots " + runtime.JoinRoles(built) + ", now " + runtime.JoinRoles(append(slices.Clone(restarted.issueRoles), "checker-2"))
	if drifted := slotsDriftOf(t, g.ctx, restarted, testTree, loc.Sandbox.PodUID); !slices.Equal(drifted, []string{want}) {
		t.Errorf("PodSlotsDrift once the deployment defines the checker again = %q, want %q", drifted, []string{want})
	}
}

// The launch of a claim whose role names no App is refused, naming that role: a keyed agent's claim
// at a step of the checker, which the deployment no longer defines, launched into the reviewer slot
// of a new pod. The build's rule for a stored claim that can never start (gitHubBundles) is never
// the launching claim's, whose process would otherwise start as the checker holding the review
// App's lease. The refusal is the reviewer slot's own for the claim alone, and where the store holds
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
			options := []rigOption{
				withOptions(func(o *Options) { o.DeploymentApps = appauth.DeploymentApps{"critic": appauth.Review} }),
				withProjectTokens(refusingOwnerTokens{refuse: new(atomic.Bool)}),
			}
			if keyed {
				options = append(options, keyedReviewerAtADroppedStep(t))
			}
			g := newRig(t, nil, options...)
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
// checker, which the deployment dropped, and the plan agent implementer-2, whose first step is the
// implementer — and re-mints the slots of the plan's agents whose role does name an App. The
// checker's slot keeps the lease its build wrote, no refresh failure is logged, and implementer and
// implementer-2 take the newer lease.
func TestTheRefreshPassesOverADroppedRolesClaimAndRefreshesAPlanAgentsClaim(t *testing.T) {
	t.Parallel()
	const checker claim.Role = "checker"
	first, second := "first", "second"
	tokens := generationTokens{refusingOwnerTokens: refusingOwnerTokens{refuse: new(atomic.Bool)}}
	tokens.lease.Store(&first)
	g := newRig(t, nil,
		withOptions(func(o *Options) {
			o.DeploymentApps = appauth.DeploymentApps{checker: appauth.Implement, "critic": appauth.Review}
		}),
		withProjectTokens(&tokens),
		withPlanAgents(map[claim.Agent]claim.Role{"implementer-2": claim.RoleImplementer}))
	checkerToken, err := claim.NewToken(testProject, testTree, checker)
	if err != nil {
		t.Fatal(err)
	}
	loc := g.spawn(testSpec(t, checkerToken, checker, testTree))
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

	logs := &lockedLog{}
	restarted := secondRuntime(t, g, func(o *Options) {
		*o = g.opts
		o.DeploymentApps = appauth.DeploymentApps{"critic": appauth.Review}
		o.Log = slog.New(slog.NewTextHandler(logs, nil))
		withProjectTokens(&tokens)(g, o)
	})()
	if slices.Contains(restarted.issueRoles, checker) {
		t.Fatal("the checker is still configured after the restart: the case's premise")
	}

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
// child starts: a pod built after the checker was dropped lacks that role (runtime.PodLacks, now
// told apart from a slot the pod was not yet built with), and a kept pod built while the checker
// was defined, then restarted without it, reads the App of the role as it writes the slot's
// credential, which the credential refuses (writeLaunchCredential), whether or not the launcher
// waits for that credential. Each row has its control: the same launch of a role that names an App,
// which starts in the same pod, so no refusal is the rig's own. Each row runs again for the
// reviewer's slot, where the store holds the reviewer's claim as a key's at the checker's step and
// the plan that moved that key there (keyedReviewerAtADroppedStep).
func TestALaunchOfAClaimWhoseRoleNamesNoAppIntoAKeptPodIsRefusedBeforeAnyStart(t *testing.T) {
	t.Parallel()
	const checker claim.Role = "checker"
	dropped := appauth.DeploymentApps{"critic": appauth.Review}
	for _, keyed := range []bool{false, true} {
		name := "a pod built after the drop lacks the role"
		if keyed {
			name += " of the reviewer's claim, stored as a key's at the checker's step under its plan"
		}
		t.Run(name, func(t *testing.T) {
			reviewer, err := claim.NewToken(testProject, testTree, claim.RoleReviewer)
			if err != nil {
				t.Fatal(err)
			}
			options := []rigOption{
				withOptions(func(o *Options) { o.DeploymentApps = dropped }),
				withProjectTokens(refusingOwnerTokens{refuse: new(atomic.Bool)}),
			}
			if keyed {
				options = append(options, keyedReviewerAtADroppedStep(t))
			}
			g := newRig(t, nil, options...)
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
	for _, tc := range []struct {
		name     string
		deployed appauth.DeploymentApps
		waits    bool
		keyed    bool
		refusal  string
	}{
		{name: "the launcher waiting for no credential, the checker dropped", deployed: dropped,
			refusal: "write its slot's github credential: the role checker is none of Legion's"},
		{name: "its control, the checker still defined",
			deployed: appauth.DeploymentApps{checker: appauth.Implement, "critic": appauth.Review}},
		{name: "the launcher waiting for its credential, the checker dropped", deployed: dropped, waits: true,
			refusal: "write its slot's github credential: the role checker is none of Legion's"},
		{name: "its control, the checker still defined", waits: true,
			deployed: appauth.DeploymentApps{checker: appauth.Implement, "critic": appauth.Review}},
		{name: "the reviewer's keyed claim at the checker's step, the launcher waiting for no credential, the checker dropped",
			deployed: dropped, keyed: true, refusal: "write its slot's github credential: the role checker is none of Legion's"},
		{name: "its control, the reviewer's keyed claim with the checker still defined", keyed: true,
			deployed: appauth.DeploymentApps{checker: appauth.Implement, "critic": appauth.Review}},
		{name: "the reviewer's keyed claim at the checker's step, the launcher waiting for its credential, the checker dropped",
			deployed: dropped, waits: true, keyed: true, refusal: "write its slot's github credential: the role checker is none of Legion's"},
		{name: "its control, the reviewer's keyed claim with the checker still defined", waits: true, keyed: true,
			deployed: appauth.DeploymentApps{checker: appauth.Implement, "critic": appauth.Review}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			agent := checker
			var options []rigOption
			if tc.keyed {
				agent = claim.RoleReviewer
				options = append(options, keyedReviewerAtADroppedStep(t))
			}
			token, err := claim.NewToken(testProject, testTree, agent)
			if err != nil {
				t.Fatal(err)
			}
			g := deploymentRig(t, options...)
			loc := g.spawn(testSpec(t, token, checker, testTree))
			restarted := secondRuntime(t, g, func(o *Options) {
				*o = g.opts
				o.DeploymentApps = tc.deployed
				withProjectTokens(refusingOwnerTokens{refuse: new(atomic.Bool)})(g, o)
			})()
			launcher := redialWaiting(t, g, token, 0, false, tc.waits)
			again, err := restarted.Spawn(g.ctx, nextGeneration(testSpec(t, token, checker, testTree), 2))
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
// the claim's role, when that role names no App (a role the deployment does not define): builtSlotApp
// returns the holder's role only where it names an App, so the build does not fail minting it.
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
