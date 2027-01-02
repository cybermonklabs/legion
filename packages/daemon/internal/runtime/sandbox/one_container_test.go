package sandbox

import (
	"context"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	k8stesting "k8s.io/client-go/testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/launcher"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

func rolesLocator(token claim.Token, uid string) runtime.Locator {
	loc := sandboxLocator(token, uid)
	loc.Sandbox.Container = "roles"
	return loc
}

func TestAnIssuePodRunsEveryRoleInOneContainer(t *testing.T) {
	t.Parallel()
	opts := goldenOptions()
	opts.AgentSecrets = &AgentSecrets{URL: "https://secrets.internal.example", Audience: "agent-secrets", TokenExpiry: time.Hour}
	r, err := configure(opts)
	if err != nil {
		t.Fatal(err)
	}
	l := launchOf(t, r, rootSpec(t))
	pod := r.podTemplate(l).Spec
	if len(pod.Containers) != 1 || pod.Containers[0].Name != "roles" {
		names := make([]string, 0, len(pod.Containers))
		for _, c := range pod.Containers {
			names = append(names, c.Name)
		}
		t.Fatalf("the issue pod runs containers %v, want one, roles", names)
	}
	c := pod.Containers[0]
	want := []string{"/opt/legion/bin/legion", "launcher", "--connect", opts.StreamURL, "--sandbox", l.name, "--roles-dir", "/var/run/legion/roles"}
	for _, role := range claim.Roles {
		want = append(want, "--role", string(role))
	}
	want = append(want, "--stop-grace", "30s")
	if !slices.Equal(c.Command, want) {
		t.Errorf("the roles container runs %q, want %q", c.Command, want)
	}
	byPath := map[string]corev1.VolumeMount{}
	byName := map[string]int{}
	for _, m := range c.VolumeMounts {
		if _, twice := byPath[m.MountPath]; twice {
			t.Errorf("the roles container mounts %s twice", m.MountPath)
		}
		byPath[m.MountPath] = m
		byName[m.Name]++
	}
	for _, role := range claim.Roles {
		for path := range byPath {
			if strings.HasPrefix(path, "/var/run/legion/roles/"+string(role)+"/") {
				t.Errorf("the roles container has a Kubernetes mount under slot %s: %s", role, path)
			}
		}
	}
	for path, volume := range map[string]string{
		"/var/run/legion/roles/.homes": "role-homes", TreeRoot: issueVolume,
		"/var/run/legion/home/.config": configVolume, AgentSecretsTokenDir: agentSecretsTokenVolume,
		"/var/run/legion/roles": roleRuntimeVolume, "/var/run/legion/roles/.credentials": roleSecretsVolume,
	} {
		if got, ok := byPath[path]; !ok || got.Name != volume {
			t.Errorf("the roles container mounts %+v at %s, want volume %s", got, path, volume)
		}
	}
	for _, m := range c.VolumeMounts {
		if m.MountPath == podHome || strings.HasPrefix(m.MountPath, podHome+"/") {
			t.Errorf("the roles container mounts %s at %s, under the home every role's namespace overlays: it belongs under %s", m.Name, m.MountPath, HomeMountsDir)
		}
	}
	for _, inNamespace := range []string{earlierLauncherDir, LauncherPrivateDir, StateDir, GHConfigDir, AgentSecretsKeyDir} {
		if m := mountHolding(c, inNamespace); m != nil {
			t.Errorf("the roles container mounts %s at %s, which only a role's namespace binds (role-init)", m.Name, m.MountPath)
		}
	}
	for name, count := range byName {
		if count != 1 {
			t.Errorf("the roles container mounts volume %s %d times, want 1", name, count)
		}
	}
	var homes *corev1.Volume
	for i := range pod.Volumes {
		if pod.Volumes[i].Name == "role-homes" {
			homes = &pod.Volumes[i]
		}
	}
	if homes == nil || homes.EmptyDir == nil || homes.EmptyDir.Medium != corev1.StorageMediumDefault {
		t.Errorf("the role homes volume is %+v, want an emptyDir on the node's disk", homes)
	}
	reservation := corev1.ResourceRequirements{
		Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("2"), corev1.ResourceMemory: resource.MustParse("8Gi"), corev1.ResourceEphemeralStorage: resource.MustParse("6Gi")},
		Limits:   corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("2"), corev1.ResourceMemory: resource.MustParse("8Gi"), corev1.ResourceEphemeralStorage: resource.MustParse("80Gi")},
	}
	for _, container := range slices.Concat(pod.InitContainers, pod.Containers) {
		if !sameRequirements(container.Resources, reservation) {
			t.Errorf("container %s carries %+v, want the issue pod's one reservation %+v", container.Name, container.Resources, reservation)
		}
	}
}

func TestAnIssuePodServesItsOwnTestPostgres(t *testing.T) {
	t.Parallel()
	opts := goldenOptions()
	opts.TestPostgres = true
	r, err := configure(opts)
	if err != nil {
		t.Fatal(err)
	}
	l := launchOf(t, r, rootSpec(t))
	pod := r.podTemplate(l).Spec
	c := pod.Containers[0]
	if !slices.Contains(c.Command, "--test-postgres") {
		t.Errorf("the roles container runs %q, want --test-postgres", c.Command)
	}
	mount := mountHolding(c, TestPGDir)
	if mount == nil || mount.Name != testPGVolume || mount.ReadOnly {
		t.Errorf("the roles container mounts %+v at %s, want the writable volume %s", mount, TestPGDir, testPGVolume)
	}
	var cluster *corev1.Volume
	for i := range pod.Volumes {
		if pod.Volumes[i].Name == testPGVolume {
			cluster = &pod.Volumes[i]
		}
	}
	if cluster == nil || cluster.EmptyDir == nil || cluster.EmptyDir.Medium != corev1.StorageMediumDefault {
		t.Errorf("the test database's volume is %+v, want an emptyDir on the node's disk", cluster)
	}
	const served = "postgres://legion_test@127.0.0.1:5433/postgres?sslmode=disable"
	if value := envValue(r.mainEnvironment(l), launcher.TestPGVariable); value != served {
		t.Errorf("an issue pod's role is told %s=%q, want %q, the database an older image's server serves",
			launcher.TestPGVariable, value, served)
	}
	controller := r.mainEnvironment(launchOf(t, r, controllerSpec(t)))
	if value := envValue(controller, launcher.TestPGVariable); value != "" {
		t.Errorf("the controller is told %s=%q, want nothing", launcher.TestPGVariable, value)
	}
	refused := CheckPod(Pod{Env: map[string]string{launcher.TestPGVariable: "postgres://x@127.0.0.1:5433/postgres"}}, claim.Roles, nil,
		testOptions().Tools, []string{"ENVOY_TOKEN"}, nil, postgresStore, NoExchange, false)
	if refused == nil || !strings.Contains(refused.Error(), launcher.TestPGVariable) {
		t.Errorf("CheckPod with %s in the pod env = %v, want it refused", launcher.TestPGVariable, refused)
	}
	off, err := configure(goldenOptions())
	if err != nil {
		t.Fatal(err)
	}
	plain := off.podTemplate(launchOf(t, off, rootSpec(t))).Spec
	unused := plain.Containers[0]
	if slices.Contains(unused.Command, "--test-postgres") || slices.ContainsFunc(unused.VolumeMounts, func(m corev1.VolumeMount) bool {
		return m.Name == testPGVolume || m.MountPath == TestPGDir
	}) {
		t.Errorf("a deployment that serves no test database renders %q and mounts %+v", unused.Command, unused.VolumeMounts)
	}
	if value := envValue(off.mainEnvironment(launchOf(t, off, rootSpec(t))), launcher.TestPGVariable); value != "" {
		t.Errorf("a deployment that serves no test database tells its roles %s=%q", launcher.TestPGVariable, value)
	}
}

func TestTheImageProbeProvesTheTestPostgres(t *testing.T) {
	t.Parallel()
	for serves, want := range map[bool]bool{true: true, false: false} {
		opts := goldenOptions()
		opts.TestPostgres = serves
		r, err := configure(opts)
		if err != nil {
			t.Fatal(err)
		}
		probe := r.probeManifest("legion-probe", ImageProbe{Contract: 5}, time.Time{}).Spec.PodTemplate.Spec
		command := probe.Containers[0].Command
		flag := slices.Index(command, "--test-postgres")
		if (flag >= 0) != want {
			t.Errorf("test_postgres %t: the probe pod runs %q", serves, command)
		}
		if want && command[flag+1] != RoleProbeDir+"/"+launcher.TestPGDirName {
			t.Errorf("the probe pod serves its test database from %q, want it on its own volume under %s", command[flag+1], RoleProbeDir)
		}
	}
}

func envValue(env []corev1.EnvVar, name string) string {
	for _, entry := range env {
		if entry.Name == name {
			return entry.Value
		}
	}
	return ""
}

func sameRequirements(a, b corev1.ResourceRequirements) bool {
	same := func(x, y corev1.ResourceList) bool {
		if len(x) != len(y) {
			return false
		}
		for name, quantity := range x {
			other, ok := y[name]
			if !ok || quantity.Cmp(other) != 0 {
				return false
			}
		}
		return true
	}
	return same(a.Requests, b.Requests) && same(a.Limits, b.Limits)
}

func TestTheRolesContainerEnvironmentNamesNoRole(t *testing.T) {
	t.Parallel()
	opts := goldenOptions()
	opts.Pod.Env = map[string]string{"OPERATOR_SETTING": "operator-value"}
	r, err := configure(opts)
	if err != nil {
		t.Fatal(err)
	}
	var first []corev1.EnvVar
	for _, spec := range []runtime.SpawnSpec{rootSpec(t), workerSpec(t), childSpec(t)} {
		l := launchOf(t, r, spec)
		c := containerNamed(t, r.podTemplate(l).Spec, runtime.IssuePodContainer)
		if len(c.Env) == 0 {
			t.Fatalf("%s's launch gives the roles container no environment, want POD_UID from the downward API", spec.Role)
		}
		for _, v := range c.Env {
			if v.ValueFrom == nil && v.Name != launcher.ProbeAddressVariable {
				t.Errorf("%s's launch puts %s=%q in the roles container's own environment, want only kubelet-resolved values and the address of the probe", spec.Role, v.Name, v.Value)
			}
			for _, role := range claim.Roles {
				if strings.Contains(v.String(), string(role)) {
					t.Errorf("%s's launch puts %s, naming role %s, in the roles container's own environment", spec.Role, v.String(), role)
				}
			}
		}
		if first == nil {
			first = c.Env
		} else if !slices.EqualFunc(first, c.Env, func(a, b corev1.EnvVar) bool { return a.String() == b.String() }) {
			t.Errorf("%s's launch gives the roles container %v, another role's launch %v; the environment is the pod's, not a role's", spec.Role, c.Env, first)
		}
	}
}

func TestMicroVMLauncherReceivesOnlyOperatorMetadataInputs(t *testing.T) {
	t.Parallel()
	opts := goldenOptions()
	opts.Sandbox = SandboxConfig{Type: SandboxMicroVM, MicroVM: testMicroVM()}
	opts.Pod.Env = map[string]string{
		"LEGION_METADATA_PROJECT_NUMBER": "123456789",
		"LEGION_METADATA_INSTANCE_ID":    "987654321",
		"LEGION_METADATA_INSTANCE_ZONE":  "projects/123456789/zones/us-central1-b",
		"OPERATOR_SETTING":               "role-only",
	}
	r, err := configure(opts)
	if err != nil {
		t.Fatal(err)
	}
	c := containerNamed(t, r.podTemplate(launchOf(t, r, rootSpec(t))).Spec, runtime.IssuePodContainer)
	got := map[string]string{}
	for _, entry := range c.Env {
		if entry.ValueFrom == nil {
			got[entry.Name] = entry.Value
		}
	}
	delete(opts.Pod.Env, "OPERATOR_SETTING")
	want := maps.Clone(opts.Pod.Env)
	want[launcher.ProbeAddressVariable] = ":8170"
	if !maps.Equal(got, want) {
		t.Errorf("launcher plain environment = %v, want only %v", got, want)
	}
}

func TestMicroVMLauncherDoesNotGiveASeparateControllerTheWorkerGoogleAccount(t *testing.T) {
	t.Parallel()
	const account = "guest-worker@example-project.iam.gserviceaccount.com"
	for _, separate := range []bool{true, false} {
		opts := goldenOptions()
		vm := testMicroVM()
		vm.Metadata = &MetadataEndpoint{
			WorkloadPool: "example-project.svc.id.goog", IdentityProvider: "https://container.googleapis.com/v1/projects/example-project/locations/region/clusters/example",
			ServiceAccount: account,
		}
		opts.Sandbox = SandboxConfig{Type: SandboxMicroVM, MicroVM: vm}
		if separate {
			opts.Pod.ControllerServiceAccount = "separate-controller"
		}
		r, err := configure(opts)
		if err != nil {
			t.Fatal(err)
		}
		for _, tc := range []struct {
			spec      runtime.SpawnSpec
			container string
			mints     bool
		}{
			{rootSpec(t), runtime.IssuePodContainer, true},
			{controllerSpec(t), string(claim.RoleController), !separate},
		} {
			c := containerNamed(t, r.podTemplate(launchOf(t, r, tc.spec)).Spec, tc.container)
			command := slices.Concat(c.Command, c.Args)
			if !slices.Contains(command, "--metadata-workload-pool") {
				t.Errorf("%s: legacy metadata route is missing", tc.container)
			}
			at := slices.Index(command, "--metadata-service-account")
			if tc.mints && (at < 0 || at == len(command)-1 || command[at+1] != account) {
				t.Errorf("%s: no configured Google account in launcher arguments %v", tc.container, command)
			}
			if !tc.mints && at >= 0 {
				t.Errorf("%s: separate controller can mint the worker's Google account", tc.container)
			}
		}
	}
}

func toEarlierLayout(p *corev1.Pod) {
	var containers []corev1.Container
	for _, role := range claim.Roles {
		containers = append(containers, corev1.Container{
			Name: string(role), Image: testImage,
			Command: []string{"/opt/legion/bin/legion", "launcher", connectFlag, testOptions().StreamURL, "--token-file", earlierLauncherDir + "/" + LauncherTokenFile,
				"--sandbox", p.Name, "--role", string(role), "--private-dir", LauncherPrivateDir, "--stop-grace", "200ms"},
		})
	}
	p.Spec.Containers = containers
	p.Status = runningStatusOf(p.Spec)
}

func TestAnInjectedSidecarLeavesAPodOfTheEarlierLayout(t *testing.T) {
	t.Parallel()
	roles := make([]string, len(claim.Roles))
	for i, role := range claim.Roles {
		roles[i] = string(role)
	}
	podOf := func(names ...string) *corev1.Pod {
		pod := &corev1.Pod{}
		for _, name := range names {
			pod.Spec.Containers = append(pod.Spec.Containers, corev1.Container{Name: name})
		}
		return pod
	}
	for _, tc := range []struct {
		name  string
		names []string
		moved string
	}{
		{"the six role containers", roles, "architect, planner, implementer, tester, reviewer, merger"},
		{"the six with an injected sidecar", append([]string{"istio-proxy"}, roles...), "architect, planner, implementer, tester, reviewer, merger"},
		{"the one roles container with a sidecar", []string{runtime.IssuePodContainer, "istio-proxy"}, ""},
		{"the six beside a roles container", append(slices.Clone(roles), runtime.IssuePodContainer), ""},
		{"a role's container missing", append(slices.Clone(roles[1:]), "istio-proxy"), ""},
	} {
		moved, ok := movedLayout(podOf(tc.names...))
		if ok != (tc.moved != "") || moved.held != tc.moved {
			t.Errorf("%s %v: movedLayout = %+v, %v; want moved %q", tc.name, tc.names, moved, ok, tc.moved)
		}
	}
}

func TestAnIssuePodOfTheEarlierLayoutIsStaleForEveryRoleAndReplacedByTheNextLaunch(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	tester, reviewer := workerSpec(t), testSpec(t, otherToken, claim.RoleReviewer, testTree)
	testerLoc, reviewerLoc := g.spawn(tester), g.spawn(reviewer)
	name := testerLoc.Sandbox.Name
	g.update(g.pod(name), toEarlierLayout)
	g.eventually("the store to see the earlier layout", func() bool {
		p := g.r.storedPod(name)
		return p != nil && len(p.Spec.Containers) == len(claim.Roles)
	})
	for _, loc := range []runtime.Locator{testerLoc, reviewerLoc} {
		obs, err := g.r.Probe(g.ctx, loc)
		if err != nil {
			t.Fatalf("Probe %s: %v", loc.Claim, err)
		}
		if obs.Kind != runtime.StaleAddress || !strings.Contains(obs.Detail, "the pod's containers architect, planner, implementer, tester, reviewer, merger, now roles") {
			t.Fatalf("%s in the earlier layout: %s %q, want StaleAddress naming the layout", loc.Claim, obs.Kind, obs.Detail)
		}
	}

	tester.Generation, tester.BootToken, tester.ResumeSessionFile = 2, "boot-tester-g2", resumeSession
	tester.Plugins = &runtime.PluginInstall{PiLegion: "9.7.0", PiEnvoy: "9.6.1", Contract: 24}
	var moved runtime.Locator
	if err := g.pastTheWaitForReports(func() error {
		var err error
		moved, err = g.r.Resume(g.ctx, &testerLoc, tester)
		return err
	}); err != nil {
		t.Fatalf("Resume the tester: %v", err)
	}
	if moved.Sandbox.PodUID == testerLoc.Sandbox.PodUID {
		t.Fatalf("the installing Resume kept the earlier layout's pod %s", testerLoc.Sandbox.PodUID)
	}
	pod := g.pod(name)
	if len(pod.Spec.Containers) != 1 || pod.Spec.Containers[0].Name != "roles" {
		t.Fatalf("the replacement runs %d containers, want one, roles", len(pod.Spec.Containers))
	}
	start := lastStart(t, g, workerToken)
	if i := slices.Index(start.Argv, "--"); i < 0 || i+1 >= len(start.Argv) || start.Argv[i+1] == "/bin/sh" {
		t.Fatalf("the replaced pod's installing Resume started %q, want the plain agent: a fresh pod loads the image's plugins", start.Argv)
	}
	if obs, err := g.r.Probe(g.ctx, reviewerLoc); err != nil || !obs.Displaced {
		t.Fatalf("the reviewer's process in the replaced pod: %+v, %v; want the daemon's replacement (Displaced)", obs, err)
	}
	reviewer.Generation, reviewer.BootToken, reviewer.ResumeSessionFile = 2, "boot-reviewer-g2", resumeSession
	resumed, err := g.r.Resume(g.ctx, &reviewerLoc, reviewer)
	if err != nil {
		t.Fatalf("Resume the reviewer: %v", err)
	}
	if resumed.Sandbox.PodUID != moved.Sandbox.PodUID {
		t.Fatalf("the reviewer resumed into pod %s, want the tester's new pod %s", resumed.Sandbox.PodUID, moved.Sandbox.PodUID)
	}
	if obs, err := g.r.Probe(g.ctx, resumed); err != nil || obs.Kind != runtime.Alive {
		t.Fatalf("the reviewer in the new pod: %+v, %v; want Alive", obs, err)
	}
}

func TestAnEndedPodOfTheEarlierLayoutReportsTheRolesOwnContainer(t *testing.T) {
	t.Parallel()
	labels := claimLabels(claim.RoleTester)
	name := SandboxName(workerToken)
	pod := podObject(name, recorded, sandboxUID, labels, corev1.PodStatus{})
	toEarlierLayout(pod)
	pod.Status.Phase = corev1.PodFailed
	for i := range pod.Status.ContainerStatuses {
		status := &pod.Status.ContainerStatuses[i]
		status.State = corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 1, Reason: "Error"}}
		if status.Name == string(claim.RoleTester) {
			status.State.Terminated = &corev1.ContainerStateTerminated{ExitCode: 137, Reason: "OOMKilled"}
		}
	}
	g := newRig(t, []k8sruntime.Object{sandboxObject(t, name, sandboxUID, modeRunning, labels), pod}, withoutController())
	g.kube.PrependReactor("get", "pods", func(action k8stesting.Action) (bool, k8sruntime.Object, error) {
		if action.GetSubresource() != "log" {
			return false, nil, nil
		}
		opts, _ := action.(k8stesting.GenericAction).GetValue().(*corev1.PodLogOptions)
		if opts == nil || opts.Container == runtime.IssuePodContainer {
			return true, nil, fmt.Errorf("container %s is not valid for pod %s", runtime.IssuePodContainer, name)
		}
		return true, &k8sruntime.Unknown{Raw: []byte("the " + opts.Container + " container's last words\n")}, nil
	})
	for token, want := range map[claim.Token]string{
		workerToken: "container tester terminated (OOMKilled, exit code 137); last lines of tester:\nthe tester container's last words",
		otherToken:  "container reviewer terminated (Error, exit code 1); last lines of reviewer:\nthe reviewer container's last words",
	} {
		obs, err := g.r.Probe(g.ctx, rolesLocator(token, recorded))
		if err != nil {
			t.Fatalf("Probe %s: %v", token, err)
		}
		if obs.Kind != runtime.Gone || !strings.Contains(obs.Detail, "pod "+name+" (uid "+recorded+") Failed: ") || !strings.HasSuffix(obs.Detail, want) {
			t.Errorf("%s: %s %q, want Gone ending %q", token, obs.Kind, obs.Detail, want)
		}
		if obs.OutOfMemory {
			t.Errorf("%s: %q is marked out of memory; a container of the layout before one container is no issue pod's one container", token, obs.Detail)
		}
	}
}

func TestAnIssuePodsRoleIsReadFromItsClaimNotItsContainer(t *testing.T) {
	t.Parallel()
	broker := func(o *Options) {
		o.AgentSecrets = &AgentSecrets{URL: "https://secrets.internal.example", Audience: "agent-secrets", TokenExpiry: time.Hour}
	}
	labels := claimLabels(claim.RoleTester)
	name := SandboxName(workerToken)
	podUnder := func(t *testing.T, edit func(*Options)) *corev1.Pod {
		opts := testOptions()
		edit(&opts)
		r, err := configure(opts)
		if err != nil {
			t.Fatal(err)
		}
		spec := podOf(t, r, workerSpec(t))
		pod := podObject(name, recorded, sandboxUID, labels, runningStatusOf(spec))
		pod.Spec = spec
		return pod
	}
	recordOf := func(t *testing.T, edit func(*Options)) string {
		opts := testOptions()
		edit(&opts)
		r, err := configure(opts)
		if err != nil {
			t.Fatal(err)
		}
		record, err := r.recordFor(claim.RoleTester, 1, r.enrollsIn(nil, claim.RoleTester), false)
		if err != nil {
			t.Fatal(err)
		}
		return record
	}
	alive := shimwire.LauncherState{Child: &shimwire.LauncherChild{Generation: 1, PID: 42}}
	for _, tc := range []struct {
		name    string
		runtime func(*Options)
		record  func(*Options)
		want    runtime.ObservationKind
		detail  string
	}{
		{"an enrolled pod holding the role's own key directory", broker, nil, runtime.Alive, "role tester runs generation 1"},
		{"a generation told a moved daemon URL", func(*Options) {}, func(o *Options) { o.DaemonURL = movedDaemonURL }, runtime.StaleAddress, "LEGION_DAEMON_URL"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := sandboxObject(t, name, sandboxUID, modeRunning, labels)
			if tc.record != nil {
				s.SetAnnotations(map[string]string{addressesAnnotation(claim.RoleTester): recordOf(t, tc.record)})
			}
			g := newRig(t, []k8sruntime.Object{s, podUnder(t, tc.runtime)}, withoutController(), withOptions(tc.runtime))
			g.reportLauncher(workerToken, alive)
			obs, err := g.r.Probe(g.ctx, rolesLocator(workerToken, recorded))
			if err != nil {
				t.Fatalf("Probe: %v", err)
			}
			if obs.Kind != tc.want || !strings.Contains(obs.Detail, tc.detail) {
				t.Fatalf("%s %q, want %s naming %q", obs.Kind, obs.Detail, tc.want, tc.detail)
			}
		})
	}
}

func TestTheRolesContainerEndingEndsEveryRole(t *testing.T) {
	t.Parallel()
	labels := claimLabels(claim.RoleTester)
	name := SandboxName(workerToken)
	status := corev1.PodStatus{Phase: corev1.PodRunning, ContainerStatuses: []corev1.ContainerStatus{{
		Name: "roles", State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 137, Reason: "OOMKilled"}},
	}}}
	g := newRig(t, []k8sruntime.Object{sandboxObject(t, name, sandboxUID, modeRunning, labels), podObject(name, recorded, sandboxUID, labels, status)}, withoutController())
	for _, token := range []claim.Token{workerToken, otherToken} {
		obs, err := g.r.Probe(g.ctx, rolesLocator(token, recorded))
		if err != nil {
			t.Fatalf("Probe %s: %v", token, err)
		}
		role, _ := token.Slot()
		if obs.Kind != runtime.Gone || !strings.Contains(obs.Detail, "container roles terminated (OOMKilled, exit code 137)") ||
			!strings.Contains(obs.Detail, "last lines of "+string(role)) || strings.Contains(obs.Detail, "fake logs") {
			t.Fatalf("%s: %s %q, want Gone naming the container's end and quoting only %s's lines", token, obs.Kind, obs.Detail, role)
		}
	}
}

func TestARolesQuoteIsItsNewestLinesOfALogPastTheBound(t *testing.T) {
	t.Parallel()
	labels := claimLabels(claim.RoleTester)
	name := SandboxName(workerToken)
	status := corev1.PodStatus{Phase: corev1.PodRunning, ContainerStatuses: []corev1.ContainerStatus{{
		Name: "roles", State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 137, Reason: "OOMKilled"}},
	}}}
	g := newRig(t, []k8sruntime.Object{sandboxObject(t, name, sandboxUID, modeRunning, labels), podObject(name, recorded, sandboxUID, labels, status)}, withoutController())
	padding := strings.Repeat("x", 1000)
	var log strings.Builder
	for i := range sharedLogLines {
		fmt.Fprintf(&log, "tester: line %d %s\nreviewer: secret %d\nlauncher tick %d\n", i, padding, i, i)
	}
	if log.Len() <= sharedLogBytes {
		t.Fatalf("the log is %d bytes, not past the %d-byte bound", log.Len(), sharedLogBytes)
	}
	g.kube.PrependReactor("get", "pods", func(action k8stesting.Action) (bool, k8sruntime.Object, error) {
		if action.GetSubresource() != "log" {
			return false, nil, nil
		}
		return true, &k8sruntime.Unknown{Raw: []byte(log.String())}, nil
	})
	obs, err := g.r.Probe(g.ctx, rolesLocator(workerToken, recorded))
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	last := sharedLogLines - 1
	quote := obs.Detail[strings.Index(obs.Detail, "last lines of tester:\n")+len("last lines of tester:\n"):]
	own, container, found := strings.Cut(quote, "\n"+containerLinesHeader+"\n")
	if !found {
		t.Fatalf("the quote has no section of the container's own lines: %.200q", quote)
	}
	lines := strings.Split(own, "\n")
	if len(lines) != logTailLines || lines[len(lines)-1] != fmt.Sprintf("line %d %s", last, padding) ||
		lines[0] != fmt.Sprintf("line %d %s", last-logTailLines+1, padding) {
		t.Fatalf("the tester's quote is %d lines from %.20q to %.20q, want its last %d, line %d to line %d", len(lines), lines[0], lines[len(lines)-1], logTailLines, last-logTailLines+1, last)
	}
	if strings.Contains(own, "secret") || strings.Contains(own, "tick") {
		t.Fatalf("the tester's quote carries a sibling's or the launcher's line: %.200q", own)
	}
	ticks := strings.Split(container, "\n")
	if len(ticks) != logTailLines || ticks[0] != fmt.Sprintf("launcher tick %d", last-logTailLines+1) || ticks[len(ticks)-1] != fmt.Sprintf("launcher tick %d", last) {
		t.Fatalf("the container's own lines are %q, want the launcher's last %d ticks", ticks, logTailLines)
	}
	if strings.Contains(container, "secret") || strings.Contains(container, "tester:") {
		t.Fatalf("the container's own lines carry a role's line: %.200q", container)
	}
}

func TestARoleSetupFailureNamesTheStepThatItsRoleInitReports(t *testing.T) {
	t.Parallel()
	labels := claimLabels(claim.RoleTester)
	name := SandboxName(workerToken)
	status := corev1.PodStatus{Phase: corev1.PodRunning, ContainerStatuses: []corev1.ContainerStatus{{
		Name: workerContainer, State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}},
	}}}
	g := newRig(t, []k8sruntime.Object{sandboxObject(t, name, sandboxUID, modeRunning, labels), podObject(name, recorded, sandboxUID, labels, status)}, withoutController())
	const cause = "role-init: prepare the recorded review commits: fetch the absent review commits from origin: signal: terminated"
	g.kube.PrependReactor("get", "pods", func(action k8stesting.Action) (bool, k8sruntime.Object, error) {
		if action.GetSubresource() != "log" {
			return false, nil, nil
		}
		return true, &k8sruntime.Unknown{Raw: []byte("tester: role-init: namespaces ready\ntester: " + cause + "\n")}, nil
	})
	g.reportLauncher(workerToken, shimwire.LauncherState{LastExit: &shimwire.LauncherExit{Generation: 1, Code: shimwire.LauncherExitSetupFailed}})
	obs, err := g.r.Probe(g.ctx, rolesLocator(workerToken, recorded))
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	lead, quote, found := strings.Cut(obs.Detail, "; last lines of tester:\n")
	if obs.Kind != runtime.Gone || !found || !strings.Contains(quote, cause) {
		t.Fatalf("%s %q, want Gone quoting the tester's last line %q", obs.Kind, obs.Detail, cause)
	}
	if !strings.HasSuffix(lead, "reports generation 1 failed to prepare the role before its agent started") || strings.Contains(lead, "namespace") {
		t.Fatalf("the observation's own words are %q, want words that hold for every setup step and name none of them, as the quote names the step", lead)
	}
}

func servedTail(t *testing.T, action k8stesting.Action, log []string) []byte {
	t.Helper()
	options, ok := action.(k8stesting.GenericAction).GetValue().(*corev1.PodLogOptions)
	if !ok || options.TailLines == nil {
		t.Fatalf("a log read with no TailLines: %#v", action)
	}
	tail := log[max(0, len(log)-int(*options.TailLines)):]
	return []byte(strings.Join(tail, "\n") + "\n")
}

func TestTheSharedLogsReadIsBoundedInBytes(t *testing.T) {
	t.Parallel()
	labels := claimLabels(claim.RoleTester)
	name := SandboxName(workerToken)
	status := corev1.PodStatus{Phase: corev1.PodRunning, ContainerStatuses: []corev1.ContainerStatus{{
		Name: "roles", State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 137, Reason: "OOMKilled"}},
	}}}
	g := newRig(t, []k8sruntime.Object{sandboxObject(t, name, sandboxUID, modeRunning, labels), podObject(name, recorded, sandboxUID, labels, status)}, withoutController())
	padding := strings.Repeat("x", 64<<10)
	log := make([]string, 0, sharedLogLines)
	for i := range sharedLogLines {
		log = append(log, fmt.Sprintf("tester: line %d %s", i, padding))
	}
	var tails []int64
	g.kube.PrependReactor("get", "pods", func(action k8stesting.Action) (bool, k8sruntime.Object, error) {
		if action.GetSubresource() != "log" {
			return false, nil, nil
		}
		tails = append(tails, *action.(k8stesting.GenericAction).GetValue().(*corev1.PodLogOptions).TailLines)
		return true, &k8sruntime.Unknown{Raw: servedTail(t, action, log)}, nil
	})
	obs, err := g.r.Probe(g.ctx, rolesLocator(workerToken, recorded))
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	if len(tails) != 2 || tails[0] != sharedLogLines || tails[1] != 63 {
		t.Fatalf("the log was read with TailLines %v, want [%d 63]", tails, sharedLogLines)
	}
	if strings.Contains(obs.Detail, logBoundNote(sharedLogReadBytes)) {
		t.Fatalf("the quote says it was cut at the bound, though its second read fit: %.200q", obs.Detail[max(0, len(obs.Detail)-200):])
	}
	if !strings.HasSuffix(obs.Detail, fmt.Sprintf("line %d %s", sharedLogLines-1, padding)) {
		t.Fatalf("the quote ends %.200q, want the container's newest line", obs.Detail[max(0, len(obs.Detail)-200):])
	}
}

func TestASharedLogStillPastTheBoundOnItsSecondReadSaysSo(t *testing.T) {
	t.Parallel()
	labels := claimLabels(claim.RoleTester)
	name := SandboxName(workerToken)
	status := corev1.PodStatus{Phase: corev1.PodRunning, ContainerStatuses: []corev1.ContainerStatus{{
		Name: "roles", State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 137, Reason: "OOMKilled"}},
	}}}
	g := newRig(t, []k8sruntime.Object{sandboxObject(t, name, sandboxUID, modeRunning, labels), podObject(name, recorded, sandboxUID, labels, status)}, withoutController())
	padding := strings.Repeat("x", 64<<10)
	log := make([]string, 0, sharedLogLines)
	for i := range sharedLogLines {
		if i < sharedLogLines/2 {
			log = append(log, fmt.Sprintf("tester: short %d", i))
		} else {
			log = append(log, fmt.Sprintf("tester: line %d %s", i, padding))
		}
	}
	served := 0
	g.kube.PrependReactor("get", "pods", func(action k8stesting.Action) (bool, k8sruntime.Object, error) {
		if action.GetSubresource() != "log" {
			return false, nil, nil
		}
		served++
		return true, &k8sruntime.Unknown{Raw: servedTail(t, action, log)}, nil
	})
	obs, err := g.r.Probe(g.ctx, rolesLocator(workerToken, recorded))
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	if !strings.HasSuffix(obs.Detail, logBoundNote(sharedLogReadBytes)) {
		t.Fatalf("the quote is %.300q…%.200q, want it ending with %q", obs.Detail, obs.Detail[max(0, len(obs.Detail)-200):], logBoundNote(sharedLogReadBytes))
	}
	if last := fmt.Sprintf("line %d ", sharedLogLines-1); strings.Contains(obs.Detail, last) {
		t.Fatalf("the quote carries %q, though its second read stopped at the bound", last)
	}
	if strings.Contains(obs.Detail, "short ") {
		t.Fatalf("the quote carries a line of the first read's, not the second's: %.200q", obs.Detail)
	}
	if served != 2 {
		t.Fatalf("the log was read %d times for one role, want twice", served)
	}
}

func TestASharedLogsFailedSecondReadKeepsTheFirstRead(t *testing.T) {
	t.Parallel()
	labels := claimLabels(claim.RoleTester)
	name := SandboxName(workerToken)
	status := corev1.PodStatus{Phase: corev1.PodRunning, ContainerStatuses: []corev1.ContainerStatus{{
		Name: "roles", State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 137, Reason: "OOMKilled"}},
	}}}
	g := newRig(t, []k8sruntime.Object{sandboxObject(t, name, sandboxUID, modeRunning, labels), podObject(name, recorded, sandboxUID, labels, status)}, withoutController())
	padding := strings.Repeat("x", 64<<10)
	log := make([]string, 0, sharedLogLines)
	for i := range sharedLogLines {
		log = append(log, fmt.Sprintf("tester: line %d %s", i, padding))
	}
	served := 0
	g.kube.PrependReactor("get", "pods", func(action k8stesting.Action) (bool, k8sruntime.Object, error) {
		if action.GetSubresource() != "log" {
			return false, nil, nil
		}
		served++
		if served == 2 {
			return true, nil, context.DeadlineExceeded
		}
		return true, &k8sruntime.Unknown{Raw: servedTail(t, action, log)}, nil
	})
	obs, err := g.r.Probe(g.ctx, rolesLocator(workerToken, recorded))
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	if served != 2 {
		t.Fatalf("the log was read %d times for one role, want twice", served)
	}
	if strings.Contains(obs.Detail, "could not be read") {
		t.Fatalf("the quote dropped the first read for the second's error: %.300q", obs.Detail)
	}
	if !strings.Contains(obs.Detail, fmt.Sprintf("line 126 %s", padding)) {
		t.Fatalf("the quote %.300q…%.200q lacks the first read's last whole line", obs.Detail, obs.Detail[max(0, len(obs.Detail)-200):])
	}
	if !strings.HasSuffix(obs.Detail, logBoundNote(sharedLogReadBytes)) {
		t.Fatalf("the quote ends %.200q, want %q", obs.Detail[max(0, len(obs.Detail)-200):], logBoundNote(sharedLogReadBytes))
	}
}

func TestABoundedReadOfTheSharedLogDropsTheLineItStoppedInside(t *testing.T) {
	t.Parallel()
	labels := claimLabels(claim.RoleTester)
	name := SandboxName(workerToken)
	status := corev1.PodStatus{Phase: corev1.PodRunning, ContainerStatuses: []corev1.ContainerStatus{{
		Name: "roles", State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 137, Reason: "OOMKilled"}},
	}}}
	g := newRig(t, []k8sruntime.Object{sandboxObject(t, name, sandboxUID, modeRunning, labels), podObject(name, recorded, sandboxUID, labels, status)}, withoutController())
	padding := strings.Repeat("x", 32<<10)
	var log strings.Builder
	last := -1
	for i := 0; ; i++ {
		line := fmt.Sprintf("tester: line %d %s\n", i, padding)
		if log.Len()+len(line)+100 > sharedLogReadBytes {
			break
		}
		log.WriteString(line)
		last = i
	}
	head, url := "tester: unfinished ", " https://planted-user"
	log.WriteString(head + strings.Repeat("y", sharedLogReadBytes+1-log.Len()-len(head)-len(url)) + url)
	log.WriteString("-1@example.com/path?token=planted-query-token-1\ntester: newest\n")
	stream := log.String()
	if !strings.HasSuffix(stream[:sharedLogReadBytes+1], url) {
		t.Fatalf("the read bound falls after %q, not inside the URL's user name", stream[sharedLogReadBytes-40:sharedLogReadBytes+1])
	}
	g.kube.PrependReactor("get", "pods", func(action k8stesting.Action) (bool, k8sruntime.Object, error) {
		if action.GetSubresource() != "log" {
			return false, nil, nil
		}
		return true, &k8sruntime.Unknown{Raw: []byte(stream)}, nil
	})
	obs, err := g.r.Probe(g.ctx, rolesLocator(workerToken, recorded))
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	if at := strings.Index(obs.Detail, "planted-user"); at >= 0 {
		t.Fatalf("the quote holds %.200q, the start of the URL's user name the read stopped inside", obs.Detail[max(0, at-40):])
	}
	if strings.Contains(obs.Detail, "unfinished") {
		t.Fatalf("the quote holds the line the read stopped inside: %.300q", obs.Detail[max(0, len(obs.Detail)-300):])
	}
	if want := fmt.Sprintf("line %d %s\n%s", last, padding, logBoundNote(sharedLogReadBytes)); !strings.HasSuffix(obs.Detail, want) {
		t.Fatalf("the quote ends %.200q, want the last whole line, line %d, and then %q", obs.Detail[max(0, len(obs.Detail)-200):], last, logBoundNote(sharedLogReadBytes))
	}
}

func TestARolesQuoteIsItsOwnLinesOfTheSharedLog(t *testing.T) {
	t.Parallel()
	log := strings.Join([]string{
		"launcher: connected",
		"tester: one",
		"reviewer: not mine",
		"tester: two",
		"testers: not mine either",
		"tester: three",
		"tester: four",
	}, "\n")
	if got, want := roleLines(log, claim.RoleTester, 3), "two\nthree\nfour"; got != want {
		t.Errorf("roleLines = %q, want %q", got, want)
	}
	if got := roleLines(log, claim.RoleMerger, 3); got != "" {
		t.Errorf("roleLines of a role with no lines = %q, want none", got)
	}
	if got, want := containerLines(log, 3, claim.Roles), "launcher: connected\ntesters: not mine either"; got != want {
		t.Errorf("containerLines = %q, want %q", got, want)
	}
}

func TestEachRolesQuoteCarriesTheLaunchersCrash(t *testing.T) {
	t.Parallel()
	labels := claimLabels(claim.RoleTester)
	name := SandboxName(workerToken)
	status := corev1.PodStatus{Phase: corev1.PodRunning, ContainerStatuses: []corev1.ContainerStatus{{
		Name: "roles", State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 2, Reason: "Error"}},
	}}}
	g := newRig(t, []k8sruntime.Object{sandboxObject(t, name, sandboxUID, modeRunning, labels), podObject(name, recorded, sandboxUID, labels, status)}, withoutController())
	log := strings.Join([]string{
		"tester: forged by a fragment",
		"tester: running the suite",
		"reviewer: reading the diff",
		"panic: runtime error: index out of range [3] with length 3",
		"",
		"goroutine 7 [running]:",
	}, "\n") + "\n"
	g.kube.PrependReactor("get", "pods", func(action k8stesting.Action) (bool, k8sruntime.Object, error) {
		if action.GetSubresource() != "log" {
			return false, nil, nil
		}
		return true, &k8sruntime.Unknown{Raw: []byte(log)}, nil
	})
	for token, want := range map[claim.Token]string{
		workerToken: "last lines of tester:\nrunning the suite\n" + containerLinesHeader + "\npanic: runtime error: index out of range [3] with length 3\n\ngoroutine 7 [running]:",
		otherToken:  "last lines of reviewer:\nreading the diff\n" + containerLinesHeader + "\npanic: runtime error: index out of range [3] with length 3\n\ngoroutine 7 [running]:",
	} {
		obs, err := g.r.Probe(g.ctx, rolesLocator(token, recorded))
		if err != nil {
			t.Fatalf("Probe %s: %v", token, err)
		}
		if obs.Kind != runtime.Gone || !strings.HasSuffix(obs.Detail, want) {
			t.Errorf("%s: %s %q, want Gone ending %q", token, obs.Kind, obs.Detail, want)
		}
	}
}

func TestARolesFirstWholeLineAfterTheByteCutIsQuoted(t *testing.T) {
	t.Parallel()
	labels := claimLabels(claim.RoleTester)
	name := SandboxName(workerToken)
	status := corev1.PodStatus{Phase: corev1.PodRunning, ContainerStatuses: []corev1.ContainerStatus{{
		Name: "roles", State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 1, Reason: "Error"}},
	}}}
	g := newRig(t, []k8sruntime.Object{sandboxObject(t, name, sandboxUID, modeRunning, labels), podObject(name, recorded, sandboxUID, labels, status)}, withoutController())
	reviewer := "reviewer: " + strings.Repeat("r", 33000) + "\n"
	first := len(reviewer)
	log := reviewer + "tester: fatal setup error\n" + strings.Repeat(reviewer, 31)
	if over := len(log) - sharedLogBytes; over <= 0 || over >= first {
		t.Fatalf("the log is %d bytes, %d past the bound; want the byte cut inside its first, %d-byte line", len(log), over, first)
	}
	g.kube.PrependReactor("get", "pods", func(action k8stesting.Action) (bool, k8sruntime.Object, error) {
		if action.GetSubresource() != "log" {
			return false, nil, nil
		}
		return true, &k8sruntime.Unknown{Raw: []byte(log)}, nil
	})
	obs, err := g.r.Probe(g.ctx, rolesLocator(workerToken, recorded))
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	if obs.Kind != runtime.Gone || !strings.HasSuffix(obs.Detail, "last lines of tester:\nfatal setup error") {
		t.Fatalf("%s %.300q, want Gone quoting the tester's only line", obs.Kind, obs.Detail)
	}
}

func TestTheBootCensusPassesBothIssuePodLayouts(t *testing.T) {
	t.Parallel()
	issue := claimLabels(claim.RoleArchitect)
	for name, containers := range map[string][]string{
		"one container": {"roles"},
		"the earlier layout, one container per workflow role": workflowContainers(),
	} {
		t.Run(name, func(t *testing.T) {
			sandboxes := newDynamic(t, sandboxRunning(t, "legion-legion-legion-208", issue, containers...)).Resource(sandboxGVR).Namespace(testNamespace)
			if err := rejectLegacyIssueSandboxes(t.Context(), sandboxes, testProject, testOptions().IssueDisks(), slogTo(io.Discard)); err != nil {
				t.Fatalf("census = %v, want none", err)
			}
		})
	}
	sandboxes := newDynamic(t, sandboxRunning(t, "legion-legion-legion-208", issue, "roles", "tester")).Resource(sandboxGVR).Namespace(testNamespace)
	if err := rejectLegacyIssueSandboxes(t.Context(), sandboxes, testProject, testOptions().IssueDisks(), slogTo(io.Discard)); err == nil || !strings.Contains(err.Error(), "legion-legion-legion-208") {
		t.Fatalf("census of an issue pod running roles and a role container = %v, want it refused by name", err)
	}
}

func TestCheckPodRefusesAMountARolesNamespaceHides(t *testing.T) {
	t.Parallel()
	mountAt := func(path string) Pod {
		return Pod{
			Volumes:      []corev1.Volume{{Name: "share", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}}},
			VolumeMounts: []corev1.VolumeMount{{Name: "share", MountPath: path}},
		}
	}
	for _, path := range []string{
		"/tmp", "/var/tmp", "/run/lock", "/var/lock", "/dev/shm", "/run", "/dev", "/var/run/legion/roles", "/var/run/legion/roles/tester", "/var/run/legion/roles/.homes",
		"/var/run/lock", "/run/shm", "/var/run/shm", "/var/run", "/run/legion/roles", "/run/legion/roles/tester/gh", "/run/legion/home",
		"/home", "/home/legion", "/home/legion/.config", "/home/legion/.config/jj", "/var/run/legion",
		"/var/run/legion/gh", "/var/run/legion/gh/x", "/var/run/legion/private", "/var/run/legion/state", "/var/run/legion/agent-secrets",
		"/var/run/legion/home", "/var/run/legion/home/.config",
	} {
		if err := CheckPod(mountAt(path), claim.Roles, nil, testOptions().Tools, nil, nil, ompsessions.Store{}, NoExchange, false); err == nil {
			t.Errorf("a mount at %s passed, want it refused", path)
		}
	}
	for _, path := range []string{
		"/tmp/cache", "/var/tmp/cache", "/run/lock/operator", "/var/lock/operator", "/dev/shm/operator", "/run/shm/operator", "/home/legion/.cache/operator",
		"/run/operator", "/var/run/operator",
	} {
		if err := CheckPod(mountAt(path), claim.Roles, nil, testOptions().Tools, nil, nil, ompsessions.Store{}, NoExchange, false); err != nil {
			t.Errorf("a mount at %s was refused: %v; role-init carries it back", path, err)
		}
	}
}

func TestCheckPodRefusesAMountAtOrUnderARolesOwnDevices(t *testing.T) {
	t.Parallel()
	mountAt := func(path string) Pod {
		return Pod{
			Volumes:      []corev1.Volume{{Name: "share", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}}},
			VolumeMounts: []corev1.VolumeMount{{Name: "share", MountPath: path}},
		}
	}
	for path, device := range map[string]string{
		"/dev/pts": "/dev/pts", "/dev/pts/operator": "/dev/pts", "/dev/mqueue": "/dev/mqueue", "/dev/mqueue/x": "/dev/mqueue",
		"/dev/ptmx": "/dev/ptmx", "/proc": "/proc", "/proc/sys": "/proc", "/proc/self/fd": "/proc",
	} {
		err := CheckPod(mountAt(path), claim.Roles, nil, testOptions().Tools, nil, nil, ompsessions.Store{}, NoExchange, false)
		if err == nil || !strings.Contains(err.Error(), "overlaps "+device+", which every role's namespace in an issue pod replaces with a filesystem of its own") {
			t.Errorf("a mount at %s = %v, want it refused naming %s", path, err, device)
		}
	}
	if err := CheckPod(mountAt("/dev/operator"), claim.Roles, nil, testOptions().Tools, nil, nil, ompsessions.Store{}, NoExchange, false); err != nil {
		t.Errorf("a mount at /dev/operator was refused: %v; role-init replaces nothing there", err)
	}
}
