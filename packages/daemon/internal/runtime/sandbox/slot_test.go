package sandbox

import (
	"slices"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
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
	issue, _, ok := workerToken.Cut()
	if !ok {
		t.Fatalf("Cut(%s) names no issue", workerToken)
	}
	agent := claim.Token(issue + "-implementer-2")
	for token, want := range map[claim.Token]claim.Agent{
		agent:           "implementer-2",
		workerToken:     claim.Agent(claim.RoleTester),
		controllerToken: claim.Agent(claim.RoleController),
	} {
		if got, ok := token.Slot(); !ok || got != want {
			t.Errorf("%s.Slot() = %q, %t; want %q", token, got, ok, want)
		}
	}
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
