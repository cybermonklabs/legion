package sandbox

import (
	"context"
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// operatorVolumePod is an operator's pod of one emptyDir volume, name.
func operatorVolumePod(name string) Pod {
	return Pod{Volumes: []corev1.Volume{{Name: name, VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}}}}
}

// An operator's pod volume may not take the name of a volume Legion gives the slot of a role a
// launcher runs: one of Legion's six, a role the deployment defines, or the controller's. A name
// of the form of a slot's volume, `<launcher, private, state, gh or agent-secrets-key>-<agent>`,
// where the agent is a name an issue's plan can give beside its role's own, such as
// `implementer-2`, collides with the slot of that agent wherever a plan names it, which no check
// at the daemon's boot can see, since no plan is known then. Such an agent is named `<role>-<n>`,
// from 2, the role cut so the name holds at most 32 bytes (claim.NumberedAgentName), for a role
// that exists now, Legion's or one the deployment defines. A configuration may already hold such a
// name, so the daemon takes it with a warning that names the volume, the form and the agent, and
// says that Kubernetes refuses a pod with two volumes of one name (PodVolumeWarnings). A name no
// agent can take, such as `gh-cache`, stays the operator's, with no warning.
func TestAnOperatorVolumeOfASlotsFormIsTakenAndOneOfARolesSlotRefused(t *testing.T) {
	t.Parallel()
	// long is a role the deployment defines, of the grammar's full 32 bytes: its numbered agents
	// take the role cut to fit.
	long := strings.Repeat("r", 32)
	issueRoles := append(slices.Clone(claim.Roles), claim.Role(long))
	roles := append(slices.Clone(issueRoles), claim.RoleController)
	check := func(name string) error {
		return CheckPod(operatorVolumePod(name), issueRoles, nil, testOptions().Tools, nil, nil, ompsessions.Store{}, NoExchange)
	}
	for _, name := range []string{"launcher-implementer", "private-tester", "state-controller", "gh-architect", "agent-secrets-key-merger", "gh-" + long} {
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
		"gh-" + long[:30] + "-2":     {"gh", long[:30] + "-2"}, "launcher-" + long[:29] + "-10": {"launcher", long[:29] + "-10"},
	} {
		if err := check(name); err != nil {
			t.Errorf("CheckPod of an operator volume %s = %v, want it taken: it collides with no slot of a role", name, err)
		}
		want := []string{"runtime.kubernetes.pod.volumes[0].name " + name + " has the form " + slot[0] + "-<slot> of a volume Legion gives each slot of a pod, and collides with the " +
			slot[0] + " volume of the slot of an agent named " + slot[1] + " wherever an issue's plan names one, and Kubernetes refuses a pod with two volumes of one name: rename the volume"}
		if got := PodVolumeWarnings(operatorVolumePod(name), roles); !slices.Equal(got, want) {
			t.Errorf("PodVolumeWarnings of an operator volume %s = %q, want %q", name, got, want)
		}
	}
	for _, name := range []string{
		"gh-cache", "private-a", "launcher-security-reviewer", "agent-secrets-key-checker", "state-cache-2",
		"state-implementer-1", "state-implementer-02", "state-controller-2", "gh-" + long[:31] + "-2",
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

// The slot volume of a numbered agent of a role the deployment defines, `launcher-checker-2`, is
// warned of while the deployment defines `checker`, and taken with no warning once it does not,
// since no agent of a plan takes the name of a role that does not exist; the role's own name,
// `launcher-checker`, is no numbered agent's and gets no warning either way.
func TestAVolumeOfADeploymentRolesNumberedAgentIsWarnedOfWhileTheRoleExists(t *testing.T) {
	t.Parallel()
	legion := slices.Clone(claim.Roles)
	withChecker := append(slices.Clone(legion), "checker")
	for _, roles := range [][]claim.Role{legion, withChecker} {
		if warnings := PodVolumeWarnings(operatorVolumePod("launcher-checker"), roles); len(warnings) != 0 {
			t.Errorf("PodVolumeWarnings of launcher-checker among %v = %q, want none: no numbered agent takes the name checker", roles, warnings)
		}
	}
	numbered := operatorVolumePod("launcher-checker-2")
	if warnings := PodVolumeWarnings(numbered, withChecker); len(warnings) != 1 || !strings.HasPrefix(warnings[0], "runtime.kubernetes.pod.volumes[0].name launcher-checker-2 has the form launcher-<slot>") {
		t.Errorf("PodVolumeWarnings of launcher-checker-2 with the checker among the roles = %q, want the one warning of launcher-checker-2", warnings)
	}
	if warnings := PodVolumeWarnings(numbered, legion); len(warnings) != 0 {
		t.Errorf("PodVolumeWarnings of launcher-checker-2 with no checker among the roles = %q, want none: no agent takes the name checker-2", warnings)
	}
}

// An agent's slot can be a name that is not a role. Its process still belongs to the issue pod,
// and its observation reads the address record for its slot alone.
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
		record, err := earlier.recordFor(slot, 1, earlier.enrollsIn(nil, slot), earlier.dispatch.Bearer != "")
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

// secondImplementer is the agent of a plan's second implementer step on the rig's issue: a name
// that is no role of the runtime.
var secondImplementer = claim.Token("legion-legion-legion-208-implementer-2")

// withPlanAgents is a store whose plan in force of the rig's issue names agents, each with the role
// of its first step (Store.PlanAgents).
func withPlanAgents(agents map[claim.Agent]claim.Role) rigOption {
	return func(_ *rig, o *Options) { o.Store.(*fakeStore).plan(testTree, agents) }
}

// An issue pod has a slot for each role of the runtime and for each agent name of the issue's
// plan that no role has: the first launch builds `--role implementer-2` with that slot's launcher,
// gh, private and state volumes and its Secret, which holds the App of the agent's first step, and a
// hello of that slot is taken as the claim `…-implementer-2`. A plan whose names are all roles
// builds the pod a plan of no agents builds, byte for byte.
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
	for _, volume := range []string{roleVolume(claim.SlotVolumeLauncher, "implementer-2"), roleVolume(claim.SlotVolumePrivate, "implementer-2"),
		roleVolume(claim.SlotVolumeState, "implementer-2"), roleVolume(claim.SlotVolumeGH, "implementer-2")} {
		if !slices.ContainsFunc(pod.Spec.Volumes, func(v corev1.Volume) bool { return v.Name == volume }) {
			t.Errorf("the pod has no volume %s", volume)
		}
	}
	secret := g.secret(roleSecretName(name, "implementer-2"))
	if secret == nil {
		t.Fatalf("the Sandbox has no Secret %s", roleSecretName(name, "implementer-2"))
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
	g.r.launchers.mu.Lock()
	_, accepted := g.r.launchers.sessions[secondImplementer]
	g.r.launchers.mu.Unlock()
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

// A real stored plan first gives checker to key k, then removes its original task and retains
// that name on tester:k. The configured checker has no current role row or claim. The production
// PlanAgents selector feeds the build and drift reads, not a precomputed fake map. Its checker
// entry must not replace the checker's canonical slot/App; the tester uses its tester/review slot,
// while a separate named implementer receives its own slot/implement App. Adding another keyed
// implementer after the build must make that pod drift for its missing slot.
//
// Control: removing agentSlots' exact runtime-role filter appends checker as a named tester slot.
// The emitted launcher list then duplicates checker and its credential becomes a review lease.
func TestATestersCanonicalSlotKeepsItsAppWhenAnotherRoleNameIsRetained(t *testing.T) {
	t.Parallel()
	st := keptPodStore(t)
	records := record.NewStore()
	ctx := t.Context()
	version, next := keyRetainedPlan(t, st, record.PlanStep{Role: "checker", Type: "testing"}, "test", "tester")
	if next[0].Agent != "checker" || next[1].Agent != "implementer-2" {
		t.Fatalf("retained/fresh names = %s/%s, want checker/implementer-2", next[0].Agent, next[1].Agent)
	}
	workName := next[1].Agent
	var checkerRows, claims int
	if err := st.Pool().QueryRow(ctx, `select
		(select count(*) from plan_steps where issue = $1 and role = 'checker'),
		(select count(*) from claims where issue = $1)`, testTree).Scan(&checkerRows, &claims); err != nil {
		t.Fatal(err)
	}
	if checkerRows != 0 || claims != 0 {
		t.Fatalf("premise: checker role rows/claims = %d/%d, want neither", checkerRows, claims)
	}
	agents, err := st.PlanAgents(ctx, testProject, testTree)
	if want := map[claim.Agent]claim.Role{"checker": claim.RoleTester, workName: claim.RoleImplementer}; err != nil || !maps.Equal(agents, want) {
		t.Fatalf("the stored plan's agents = %v (%v), want %v", agents, err, want)
	}
	source := &storedPlanSlots{plans: st}
	g := newRig(t, nil,
		withOptions(func(o *Options) {
			o.RoleApps.Deployed = appauth.DeploymentApps{"checker": appauth.Implement}
		}),
		withProjectTokens(refusingOwnerTokens{refuse: new(atomic.Bool)}),
		withOptions(func(o *Options) {
			source.Store, o.Store = o.Store, source
		}))
	tester, err := claim.NewToken(testProject, testTree, claim.RoleTester)
	if err != nil {
		t.Fatal(err)
	}
	loc := g.spawn(testSpec(t, tester, claim.RoleTester, testTree))
	slots := append(slices.Clone(g.r.issueRoles), claim.Role(workName))
	if got := builtRoles(g.pod(loc.Sandbox.Name).Spec); !slices.Equal(got, slots) {
		t.Fatalf("the emitted launcher slots = %v, want %v; checker keeps its canonical slot", got, slots)
	}
	testCredential := slotHostsToken(t, g, loc.Sandbox.Name, claim.RoleTester)
	checkerCredential := slotHostsToken(t, g, loc.Sandbox.Name, "checker")
	workCredential := slotHostsToken(t, g, loc.Sandbox.Name, claim.Role(workName))
	if !strings.HasPrefix(testCredential, "ghs_"+string(appauth.Review)+"_") ||
		!strings.HasPrefix(checkerCredential, "ghs_"+string(appauth.Implement)+"_") ||
		!strings.HasPrefix(workCredential, "ghs_"+string(appauth.Implement)+"_") ||
		testCredential == checkerCredential {
		t.Fatalf("tester/checker/worker slot credentials = %q/%q/%q; want review/implement/implement Apps",
			testCredential, checkerCredential, workCredential)
	}
	if drift := slotsDriftOf(t, g.ctx, g.r, testTree, loc.Sandbox.PodUID); len(drift) != 0 {
		t.Fatalf("the current pod's slot drift = %v, want none", drift)
	}
	var laterName claim.Agent
	if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		earlier, err := records.PlanStepsOf(ctx, tx, testTree)
		if err != nil {
			return err
		}
		held, err := records.KeyNames(ctx, tx, testTree)
		if err != nil {
			return err
		}
		later := record.PlanTask{Issue: testTree, Generation: 1, Task: "later", PlanVersion: 3,
			BlockText: "More independent work.", State: record.TaskWaiting}
		next := record.NameAgents(earlier, held, nil, []record.PlanStep{
			{Issue: testTree, Generation: 1, Task: later.Task, Position: 1, Role: "implementer", Type: "implementation", AgentKey: "later"},
		})
		laterName = next[0].Agent
		version.Version = 3
		return records.PutPlan(ctx, tx, version, []record.PlanTask{later}, next)
	}); err != nil {
		t.Fatalf("add a later keyed agent: %v", err)
	}
	now := append(slices.Clone(slots), claim.Role(laterName))
	wantDrift := "slots " + runtime.JoinRoles(slots) + ", now " + runtime.JoinRoles(now)
	if drift := slotsDriftOf(t, g.ctx, g.r, testTree, loc.Sandbox.PodUID); !slices.Equal(drift, []string{wantDrift}) {
		t.Fatalf("the stored plan's new agent gives slot drift %v, want %q", drift, wantDrift)
	}
}

// keyRetainedPlan stores in st two versions of a plan of testTree, and answers the second version
// and its steps as NameAgents named them. The first version runs key k at a step of first's role
// and type, and then a retiring key, which takes the name implementer. The second removes that
// task, which deletes its steps, and runs k at a testing step of laterRole in task laterTask beside
// a fresh implementation key in task work. So k keeps the name of first's role, which the first
// version gave it (Store.KeyNames), and the fresh key takes implementer-2, since the retiring key
// holds implementer. The callers check those names.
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

// storedPlanSlots keeps the rig's runtime store except for its real stored-plan selector.
type storedPlanSlots struct {
	Store
	plans *store.Store
}

func (s *storedPlanSlots) PlanAgents(ctx context.Context, project, issue string) (map[claim.Agent]claim.Role, error) {
	return s.plans.PlanAgents(ctx, project, issue)
}

// The gh refresh passes over the slot of an agent of the plan in which no stored claim runs yet: its
// name is no role's, so no App names it (appauth.AppRoleFor), and nothing in it reads its files. The
// slot keeps the App the pod's build wrote into it, that of the agent's first step, through a tick
// that re-mints every other slot's lease, because the refresh never reads that slot's Secret. Once a
// claim of that agent is stored, the refresh renders its slot for that claim's role as every other.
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

// forgetLauncherCredentials, the daemon's forget of a deleted Sandbox, drops the launcher
// credential of every slot of that Sandbox, a plan agent's among them, since its built role is in
// the stored template and so in sandboxRoles.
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

// Two agents of one role run in one issue pod at one time, each in the slot of its own name: a
// launch of `…-implementer` while `…-implementer-2` runs keeps the pod, starts in the slot
// `implementer` with that slot's state home and address record, and sends no stop to the
// launcher of `…-implementer-2`, whose generation goes on; each slot's Secret holds the implement
// App's token. A slot picked by the role would put both agents in one slot, where the second's
// start takes the first's state home and address record from under it.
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
		if got, want := startEnv(lastStart(t, g, token))["XDG_STATE_HOME"], roleStateHome(claim.Agent(slot)); got != want {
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

// CheckPod runs before any Kubernetes object is created, even with no operator volumes.
func TestCheckPodRefusesInvalidPhysicalSlotsBeforePodCreation(t *testing.T) {
	t.Parallel()
	for _, role := range []claim.Role{"probe-", "probe", "probe-2", "probe--2"} {
		err := CheckPod(Pod{}, append(slices.Clone(claim.Roles), role), nil, testOptions().Tools, nil, nil, ompsessions.Store{}, NoExchange)
		if role == "probe-" {
			if err == nil || !strings.Contains(err.Error(), "cannot name a physical slot") {
				t.Fatalf("CheckPod(%s) = %v, want the Kubernetes slot refusal", role, err)
			}
		} else if err != nil {
			t.Fatalf("CheckPod(%s) = %v, want the valid numbered or role slot accepted", role, err)
		}
	}
}
