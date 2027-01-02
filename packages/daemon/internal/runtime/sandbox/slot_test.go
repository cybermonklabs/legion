package sandbox

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"

	"github.com/cybermonklabs/legion/packages/daemon/internal/appauth"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghconfig"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/launcher"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ompsessions"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

func operatorVolumePod(name string) Pod {
	return Pod{Volumes: []corev1.Volume{{Name: name, VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}}}}
}

func TestAnOperatorVolumeOfASlotsFormIsTakenAndOneOfARolesSlotRefused(t *testing.T) {
	t.Parallel()
	issueRoles := slices.Clone(claim.Roles)
	roles := append(slices.Clone(issueRoles), claim.RoleController)
	check := func(name string) error {
		return CheckPod(operatorVolumePod(name), issueRoles, nil, testOptions().Tools, nil, nil, ompsessions.Store{}, NoExchange, false)
	}
	for _, name := range []string{"launcher-implementer", "private-tester", "state-controller", "gh-architect", "agent-secrets-key-merger"} {
		want := "runtime.kubernetes.pod.volumes[0].name " + name + " is a volume Legion puts in every pod"
		if err := check(name); err == nil || err.Error() != want {
			t.Errorf("CheckPod of an operator volume %s = %v, want %q", name, err, want)
		}
		if got := PodVolumeWarnings(operatorVolumePod(name), roles); len(got) != 0 {
			t.Errorf("PodVolumeWarnings of an operator volume %s = %q, want none: CheckPod refuses it", name, got)
		}
	}
	for name, slot := range map[string][2]string{
		"state-implementer-2": {"state", "implementer-2"}, "private-tester-10": {"private", "tester-10"},
		"agent-secrets-key-merger-3": {"agent-secrets-key", "merger-3"},
	} {
		if err := check(name); err != nil {
			t.Errorf("CheckPod of an operator volume %s = %v, want it taken: it collides with no slot of a role", name, err)
		}
		want := []string{"runtime.kubernetes.pod.volumes[0].name " + name + " uses the " + slot[0] +
			"-<slot> form reserved for the controller and earlier issue pods; in the earlier issue-pod layout it collides with the slot of " + slot[1] + ": rename the volume"}
		if got := PodVolumeWarnings(operatorVolumePod(name), roles); !slices.Equal(got, want) {
			t.Errorf("PodVolumeWarnings of an operator volume %s = %q, want %q", name, got, want)
		}
	}
	for _, name := range []string{
		"gh-cache", "private-a", "launcher-security-reviewer", "agent-secrets-key-checker", "state-cache-2",
		"state-implementer-1", "state-implementer-02", "state-controller-2", "launcher-checker-2",
		"operator-extra", "state", "statefile", "state-2", "gh-", "launchers-a",
	} {
		if got := PodVolumeWarnings(operatorVolumePod(name), roles); len(got) != 0 {
			t.Errorf("PodVolumeWarnings of an operator volume %s = %q, want none: no agent of a plan takes its name", name, got)
		}
		if err := check(name); err != nil {
			t.Errorf("CheckPod of an operator volume %s = %v, want it taken: it collides with no slot of a role", name, err)
		}
	}
}

func TestALocatorOfANameThatIsNoRoleIsAnIssuePodsAndIsObserved(t *testing.T) {
	t.Parallel()
	agent := claim.Token("legion-legion-legion-208-implementer-2")
	slot, _ := agent.Slot()
	if kind := podKindFor(launcherOf(slot)); kind != (issuePod{}) {
		t.Errorf("podKindFor(launcherOf(%s)) = %T, want the issue pod", slot, kind)
	}
	loc := sandboxLocator(agent, recorded)
	if err := loc.Validate(); err != nil {
		t.Fatalf("validate the locator of %s: %v", agent, err)
	}

	name := SandboxName(agent)
	labels := claimLabels(claim.RoleImplementer)
	opts := testOptions()
	r, err := configure(opts)
	if err != nil {
		t.Fatal(err)
	}
	containers := podOf(t, r, workerSpec(t)).Containers
	moved := testOptions()
	moved.DaemonURL = movedDaemonURL
	earlier, err := configure(moved)
	if err != nil {
		t.Fatal(err)
	}
	recordOf := func(slot claim.Role) string {
		t.Helper()
		record, err := earlier.recordFor(slot, 1, earlier.enrollsIn(nil, slot), false)
		if err != nil {
			t.Fatal(err)
		}
		return record
	}
	running := corev1.PodStatus{Phase: corev1.PodRunning, ContainerStatuses: []corev1.ContainerStatus{{
		Name: workerContainer, State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}},
	}}}
	for _, tc := range []struct {
		row    string
		slot   claim.Role
		want   runtime.ObservationKind
		detail string
	}{
		{"the record under its own slot names the moved address", launcherOf(slot), runtime.StaleAddress,
			movedAddress{"LEGION_DAEMON_URL", movedDaemonURL, opts.DaemonURL}.String()},
		{"another slot's record is not its own", claim.RoleTester, runtime.Alive, "runs generation 1"},
	} {
		t.Run(tc.row, func(t *testing.T) {
			s := sandboxObject(t, name, sandboxUID, modeRunning, labels)
			s.SetAnnotations(map[string]string{addressesAnnotation(tc.slot): recordOf(tc.slot)})
			pod := podObject(name, recorded, sandboxUID, labels, running)
			pod.Spec.Containers = containers
			g := newRig(t, []k8sruntime.Object{s, pod}, withoutController())
			g.reportLauncher(agent, shimwire.LauncherState{Child: &shimwire.LauncherChild{Generation: 1, PID: 42}})
			obs, err := g.r.Probe(g.ctx, loc)
			if err != nil {
				t.Fatalf("Probe: %v", err)
			}
			if obs.Kind != tc.want {
				t.Fatalf("kind %s, want %s (detail: %s)", obs.Kind, tc.want, obs.Detail)
			}
			if !strings.Contains(obs.Detail, tc.detail) {
				t.Errorf("detail %q lacks %q", obs.Detail, tc.detail)
			}
		})
	}
}

var secondImplementer = claim.Token("legion-legion-legion-208-implementer-2")

func withPlanAgents(agents map[claim.Agent]claim.Role) rigOption {
	return func(_ *rig, o *Options) { o.Store.(*fakeStore).plan(testTree, agents) }
}

func TestAnIssuePodHasASlotForEachAgentNameOfItsPlan(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withPlanAgents(map[claim.Agent]claim.Role{
		"implementer": claim.RoleImplementer, "reviewer": claim.RoleReviewer, "implementer-2": claim.RoleImplementer,
	}))
	loc := g.spawn(testSpec(t, deploymentImplementer, claim.RoleImplementer, testTree))
	name := loc.Sandbox.Name
	pod := g.pod(name)
	if pod == nil {
		t.Fatalf("the launch built no pod %s", name)
	}
	command := containerNamed(t, pod.Spec, runtime.IssuePodContainer).Command
	if got, want := builtRoles(pod.Spec), append(slices.Clone(claim.Roles), "implementer-2"); !slices.Equal(got, want) {
		t.Errorf("the pod's slots = %v, want %v (the launcher's command %q)", got, want, command)
	}
	const tokenPath = "implementer-2/launcher/LAUNCHER_TOKEN"
	secretName := roleSecretName(name, "implementer-2")
	if !slices.ContainsFunc(pod.Spec.Volumes, func(v corev1.Volume) bool {
		return v.Projected != nil && slices.ContainsFunc(v.Projected.Sources, func(src corev1.VolumeProjection) bool {
			return src.Secret != nil && src.Secret.Name == secretName &&
				slices.Contains(src.Secret.Items, corev1.KeyToPath{Key: "LAUNCHER_TOKEN", Path: tokenPath})
		})
	}) {
		t.Fatalf("the pod does not project %s's launcher token at %s", secretName, tokenPath)
	}
	secret := g.secret(secretName)
	if secret == nil {
		t.Fatalf("the Sandbox has no Secret %s", secretName)
	}
	if !slices.ContainsFunc(secret.OwnerReferences, func(o metav1.OwnerReference) bool { return o.UID == g.sandbox(name).UID }) {
		t.Errorf("the Secret %s is not the Sandbox's", secret.Name)
	}
	owner := string(secret.Data[GitHubDefaultKey])
	if token, err := ghconfig.TokenFromHosts(secret.Data[GitHubHostsKey(owner)]); err != nil || token != staticCredentialToken(claim.RoleImplementer) {
		t.Errorf("the implementer-2 Secret's %s hosts.yml holds %q (%v), want the implement App's %q", owner, token, err, staticCredentialToken(claim.RoleImplementer))
	}
	hello := shimwire.LauncherHello{Token: string(secret.Data[LauncherTokenFile]), Sandbox: name, Role: "implementer-2", PodUID: loc.Sandbox.PodUID, LauncherID: "l-implementer-2"}
	if handler, _, reason := g.r.LauncherResolver()(hello); handler == nil {
		t.Errorf("the launcher of the slot implementer-2 was refused: %s", reason)
	}
	accepted := launcherSessionOf(g, secondImplementer) != nil
	if !accepted {
		t.Errorf("the launcher of the slot implementer-2 is not held as %s", secondImplementer)
	}

	plain := newRig(t, nil)
	plainPod := plain.pod(plain.spawn(testSpec(t, deploymentImplementer, claim.RoleImplementer, testTree)).Sandbox.Name)
	roles := newRig(t, nil, withPlanAgents(map[claim.Agent]claim.Role{"implementer": claim.RoleImplementer, "reviewer": claim.RoleReviewer}))
	rolesPod := roles.pod(roles.spawn(testSpec(t, deploymentImplementer, claim.RoleImplementer, testTree)).Sandbox.Name)
	if !reflect.DeepEqual(plainPod.Spec, rolesPod.Spec) {
		t.Errorf("a plan whose agents are all roles built the pod\n%+v\nwant the pod a plan of no agents builds\n%+v", rolesPod.Spec, plainPod.Spec)
	}
}

func TestAnIssuePodHasASlotForEachUnretiredClaimItsPlanNoLongerSteps(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withPlanAgents(map[claim.Agent]claim.Role{"implementer": claim.RoleImplementer}))
	secondReviewer := claim.Token("legion-legion-legion-208-reviewer-2")
	g.store.mu.Lock()
	g.store.claims = append(g.store.claims,
		supervise.Claim{Token: secondImplementer, Project: testProject, Tree: testTree, Issue: testTree,
			Role: claim.RoleImplementer, State: supervise.StateLaunching, Generation: 3},
		supervise.Claim{Token: secondReviewer, Project: testProject, Tree: testTree, Issue: testTree,
			Role: claim.RoleReviewer, State: supervise.StateQueued, Over: true, Generation: 12})
	g.store.mu.Unlock()
	loc := g.spawn(testSpec(t, rootToken, claim.RoleArchitect, testTree))
	pod := g.pod(loc.Sandbox.Name)
	if pod == nil {
		t.Fatalf("the launch built no pod %s", loc.Sandbox.Name)
	}
	if got, want := builtRoles(pod.Spec), append(slices.Clone(claim.Roles), "implementer-2"); !slices.Equal(got, want) {
		t.Errorf("the pod's slots = %v, want %v: the unretired implementer-2's slot, and no slot of the retired reviewer-2", got, want)
	}
	if _, lack := g.r.PodLacks(testTree, "implementer-2", claim.RoleImplementer); lack.Any() {
		t.Errorf("the start of implementer-2 still waits for its pod (%+v), and its wait opens another round", lack)
	}
}

func TestTheNewPodOfAClosedIssueHasASlotForEachRetroThatStillWaits(t *testing.T) {
	t.Parallel()
	const first, second, ended = claim.Token("legion-legion-legion-208-task-a1"), claim.Token("legion-legion-legion-208-task-b2"), claim.Token("legion-legion-legion-208-task-c3")
	for name, tc := range map[string]struct {
		unread error
		want   []claim.Role
	}{
		"both wait":                   {want: []claim.Role{"task-a1", "task-b2"}},
		"the waits could not be read": {unread: errors.New("the store is down"), want: []claim.Role{"task-a1"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := newRig(t, nil)
			g.store.mu.Lock()
			for _, token := range []claim.Token{first, second, ended} {
				g.store.claims = append(g.store.claims, supervise.Claim{Token: token, Project: testProject, Tree: testTree, Issue: testTree,
					Role: claim.RoleImplementer, State: supervise.StateQueued, Over: true, Generation: 2})
			}
			g.store.openRetros, g.store.retrosErr = []claim.Token{first, second}, tc.unread
			g.store.mu.Unlock()
			loc := g.spawn(testSpec(t, first, claim.RoleImplementer, testTree))
			if got, want := builtRoles(g.pod(loc.Sandbox.Name).Spec), append(slices.Clone(claim.Roles), tc.want...); !slices.Equal(got, want) {
				t.Errorf("the pod's slots = %v, want %v", got, want)
			}
			_, lack := g.r.PodLacks(testTree, "task-b2", claim.RoleImplementer)
			if lack.Any() != (tc.unread != nil) {
				t.Errorf("the pod that the first retro started lacks %+v for the second, want a lack only after a failed read", lack)
			}
		})
	}
}

func keyRetainedPlan(t *testing.T, st *store.Store, first record.PlanStep, laterTask, laterRole string) (record.PlanVersion, []record.PlanStep) {
	t.Helper()
	records := record.NewStore()
	ctx := t.Context()
	architect, err := claim.NewToken(testProject, testTree, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	version := record.PlanVersion{Issue: testTree, Generation: 1, Version: 1, ArtifactID: "plan-artifact",
		Source: record.PlanSourceOwner, GivenBy: architect, GivenAt: rigNow}
	var next []record.PlanStep
	if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		original := record.PlanTask{Issue: testTree, Generation: 1, Task: "original", PlanVersion: 1,
			BlockText: "Original work.", State: record.TaskWaiting}
		earlier := record.NameAgents(nil, nil, nil, []record.PlanStep{
			{Issue: testTree, Generation: 1, Task: original.Task, Position: 1, Role: first.Role, Type: first.Type, AgentKey: "k"},
			{Issue: testTree, Generation: 1, Task: original.Task, Position: 2, Role: "implementer", Type: "implementation", AgentKey: "retired"},
		})
		if err := records.PutPlan(ctx, tx, version, []record.PlanTask{original}, earlier); err != nil {
			return err
		}
		held, err := records.KeyNames(ctx, tx, testTree)
		if err != nil {
			return err
		}
		if err := records.DeleteTasks(ctx, tx, testTree, 1, []string{original.Task}); err != nil {
			return err
		}
		next = record.NameAgents(nil, held, nil, []record.PlanStep{
			{Issue: testTree, Generation: 1, Task: laterTask, Position: 1, Role: laterRole, Type: "testing", AgentKey: "k"},
			{Issue: testTree, Generation: 1, Task: "work", Position: 1, Role: "implementer", Type: "implementation", AgentKey: "work"},
		})
		version.Version = 2
		return records.PutPlan(ctx, tx, version, []record.PlanTask{
			{Issue: testTree, Generation: 1, Task: laterTask, PlanVersion: 2, BlockText: "Take k's later step.", State: record.TaskWaiting},
			{Issue: testTree, Generation: 1, Task: "work", PlanVersion: 2, BlockText: "Implement it.", State: record.TaskWaiting},
		}, next)
	}); err != nil {
		t.Fatalf("store the keyed plan: %v", err)
	}
	return version, next
}

type storedPlanSlots struct {
	Store
	plans *store.Store
}

func (s *storedPlanSlots) PlanAgents(ctx context.Context, project, issue string) (map[claim.Agent]claim.Role, error) {
	return s.plans.PlanAgents(ctx, project, issue)
}

func TestTheRefreshOfAPlanSlotWaitsForAClaimOfItsAgent(t *testing.T) {
	t.Parallel()
	var lease atomic.Pointer[string]
	first, second := "first", "second"
	lease.Store(&first)
	g := newRig(t, nil, withPlanAgents(map[claim.Agent]claim.Role{"implementer-2": claim.RoleImplementer}), withOptions(func(o *Options) {
		o.GitHubBundles = appauth.BundlesOf(func(ctx context.Context, issue string, role claim.Role, repo ghrepo.Repository) (ghconfig.Bundle, error) {
			return namedAppBundle(*lease.Load())(ctx, issue, role, repo)
		})
	}))
	loc := g.spawn(testSpec(t, deploymentImplementer, claim.RoleImplementer, testTree))
	slot := roleSecretName(loc.Sandbox.Name, "implementer-2")
	implementer := roleSecretName(loc.Sandbox.Name, claim.RoleImplementer)
	implement := func(lease string) string { return "ghs_" + string(appauth.Implement) + "_" + lease }
	holds := func(name string) string {
		t.Helper()
		secret := g.secret(name)
		if secret == nil {
			t.Fatalf("the Sandbox has no Secret %s", name)
		}
		token, err := ghconfig.TokenFromHosts(secret.Data[GitHubHostsKey(string(secret.Data[GitHubDefaultKey]))])
		if err != nil {
			t.Fatalf("the Secret %s's default hosts.yml: %v", name, err)
		}
		return token
	}
	readSecrets := func() map[string]bool {
		read := map[string]bool{}
		for _, a := range g.requests() {
			if a.verb == "get" && a.resource == "secrets" {
				read[a.name] = true
			}
		}
		return read
	}
	if got := holds(slot); got != implement(first) {
		t.Fatalf("the build wrote %q into %s, want the implement App's %q, the App of the agent's first step", got, slot, implement(first))
	}

	lease.Store(&second)
	g.clearActions()
	g.r.refreshGitHubCredentials(g.ctx)
	read := readSecrets()
	if !read[implementer] {
		t.Fatalf("the refresh read the Secrets %v, want the implementer's among them", read)
	}
	if got := holds(implementer); got != implement(second) {
		t.Fatalf("the refresh left %q in %s, want the re-minted %q: the tick wrote no slot", got, implementer, implement(second))
	}
	if read[slot] {
		t.Errorf("the refresh read %s, want no read of the slot of an agent no stored claim is of", slot)
	}
	if got := holds(slot); got != implement(first) {
		t.Errorf("the refresh left %q in %s, want the implement App's %q the build wrote: no stored claim runs in the slot", got, slot, implement(first))
	}

	g.store.mu.Lock()
	g.store.claims = append(g.store.claims, supervise.Claim{Token: secondImplementer, Project: testProject, Issue: testTree, Role: claim.RoleImplementer, Generation: 1})
	g.store.mu.Unlock()
	g.clearActions()
	g.r.refreshGitHubCredentials(g.ctx)
	if !readSecrets()[slot] {
		t.Errorf("the refresh after a claim of implementer-2 was stored read %v, want %s among them", readSecrets(), slot)
	}
	if got := holds(slot); got != implement(second) {
		t.Errorf("the refresh after a claim of implementer-2 was stored left %q in %s, want the implement App's re-minted %q", got, slot, implement(second))
	}
}

func TestForgetLauncherCredentialsDropsEverySlotOfTheSandbox(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withPlanAgents(map[claim.Agent]claim.Role{"implementer-2": claim.RoleImplementer}))
	loc := g.spawn(testSpec(t, deploymentImplementer, claim.RoleImplementer, testTree))
	name := loc.Sandbox.Name
	s, _ := g.r.storedSandbox(name)
	if s == nil {
		t.Fatalf("no stored Sandbox %s", name)
	}
	slots := []claim.Role{claim.RoleImplementer, "implementer-2"}
	for _, slot := range slots {
		g.r.cacheLauncherCredential(s, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: roleSecretName(name, slot)}, Data: map[string][]byte{LauncherTokenFile: []byte("token")}})
	}
	g.r.forgetLauncherCredentials(s)
	for _, slot := range slots {
		if _, kept := g.r.launcherAuth.lookup(roleSecretName(name, slot), s.UID); kept {
			t.Errorf("the %s slot's credential is still held after its Sandbox %s was forgotten", slot, name)
		}
	}
}

func TestTwoAgentsOfOneRoleRunAtOneTimeInTwoSlots(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withPlanAgents(map[claim.Agent]claim.Role{
		"implementer": claim.RoleImplementer, "implementer-2": claim.RoleImplementer,
	}))
	first := g.spawn(testSpec(t, secondImplementer, claim.RoleImplementer, testTree))
	second := g.spawn(testSpec(t, deploymentImplementer, claim.RoleImplementer, testTree))
	if second.Sandbox.PodUID != first.Sandbox.PodUID {
		t.Fatalf("the launch of %s ran in pod %s, want the pod %s in which %s runs", deploymentImplementer, second.Sandbox.PodUID, first.Sandbox.PodUID, secondImplementer)
	}
	name := first.Sandbox.Name
	for _, frame := range g.sent(secondImplementer) {
		if stop, ok := frame.(shimwire.LauncherStop); ok {
			t.Errorf("the launcher of %s was sent a stop of generation %d, want its generation left running", secondImplementer, stop.Generation)
		}
	}
	s := g.sandbox(name)
	if s == nil {
		t.Fatalf("the Sandbox %s is gone", name)
	}
	for token, slot := range map[claim.Token]claim.Role{secondImplementer: "implementer-2", deploymentImplementer: claim.RoleImplementer} {
		if got, want := startEnv(lastStart(t, g, token))["XDG_STATE_HOME"], launcher.RoleStateHome(string(slot)); got != want {
			t.Errorf("the start of %s names the state home %q, want the slot %s's %q", token, got, slot, want)
		}
		if _, recorded := s.Annotations[addressesAnnotation(slot)]; !recorded {
			t.Errorf("the Sandbox holds no address record of the slot %s for %s (annotations %v)", slot, token, s.Annotations)
		}
		secret := g.secret(roleSecretName(name, slot))
		if secret == nil {
			t.Errorf("the Sandbox has no Secret %s", roleSecretName(name, slot))
			continue
		}
		owner := string(secret.Data[GitHubDefaultKey])
		if token, err := ghconfig.TokenFromHosts(secret.Data[GitHubHostsKey(owner)]); err != nil || token != staticCredentialToken(claim.RoleImplementer) {
			t.Errorf("the %s Secret's %s hosts.yml holds %q (%v), want the implement App's %q", slot, owner, token, err, staticCredentialToken(claim.RoleImplementer))
		}
	}
	for _, loc := range []runtime.Locator{first, second} {
		if obs, err := g.r.Probe(g.ctx, loc); err != nil || obs.Kind != runtime.Alive {
			t.Errorf("%s after both launches: %s (%v), want it alive", loc.Claim, obs.Kind, err)
		}
	}
}

func TestCheckPodRefusesInvalidPhysicalSlotsBeforePodCreation(t *testing.T) {
	t.Parallel()
	for _, role := range []claim.Role{"probe-", "probe", "probe-2", "probe--2"} {
		err := CheckPod(Pod{}, append(slices.Clone(claim.Roles), role), nil, testOptions().Tools, nil, nil, ompsessions.Store{}, NoExchange, false)
		if role == "probe-" {
			if err == nil || !strings.Contains(err.Error(), "cannot name a physical slot") {
				t.Fatalf("CheckPod(%s) = %v, want the Kubernetes slot refusal", role, err)
			}
		} else if err != nil {
			t.Fatalf("CheckPod(%s) = %v, want the valid numbered or role slot accepted", role, err)
		}
	}
}
