package sandbox

import (
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/launcher"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// rolesDuringFill is the golden gVisor runtime with runtime.kubernetes.roles_during_fill as on says.
func rolesDuringFill(t *testing.T, on bool) *Runtime {
	t.Helper()
	return sandboxRuntime(t, SandboxConfig{Type: SandboxGVisor}, func(o *Options) { o.RolesDuringFill = on })
}

// containerNames is the names of containers, in order.
func containerNames(containers []corev1.Container) []string {
	var out []string
	for _, c := range containers {
		out = append(out, c.Name)
	}
	return out
}

// mounts is whether c mounts the volume named volume.
func mounts(c corev1.Container, volume string) bool {
	return slices.ContainsFunc(c.VolumeMounts, func(m corev1.VolumeMount) bool { return m.Name == volume })
}

// With roles_during_fill off an issue pod is today's: workspace-init its one init container and
// the roles container its one main container, started in the issue's workspace. With the key on
// the roles container is the first init container, a native sidecar (restartPolicy Always) the
// kubelet starts before workspace-init and keeps running beside it, started in the tree's root
// and told the workspace by flag, and the main container is the holder. Everything else of the
// roles container, all of workspace-init, and the pod's volumes are the same in both shapes, so
// the provisioning Secret is still mounted in workspace-init alone. The holder reserves a sliver
// with its requests equal to its limits. The pinned Sandbox CRD declares every field the new shape
// sends, so the API server prunes none of it (restartPolicy on an init container above all: pruned,
// it would leave the launcher an init container that never ends, and workspace-init would never
// start). The boot census reads the shape as the issue pod it is, and the controller's pod is the
// same with the key on as with it off.
func TestRolesDuringFillRunsTheLauncherBesideWorkspaceInit(t *testing.T) {
	t.Parallel()
	spec := rootSpec(t)
	offRuntime, onRuntime := rolesDuringFill(t, false), rolesDuringFill(t, true)
	offLaunch, onLaunch := launchOf(t, offRuntime, spec), launchOf(t, onRuntime, spec)
	off, on := offRuntime.podTemplate(offLaunch).Spec, onRuntime.podTemplate(onLaunch).Spec

	if got := containerNames(off.InitContainers); !slices.Equal(got, []string{initContainer}) {
		t.Fatalf("with the key off the init containers are %v, want [%s]", got, initContainer)
	}
	if got := containerNames(off.Containers); !slices.Equal(got, []string{runtime.IssuePodContainer}) {
		t.Fatalf("with the key off the containers are %v, want [%s]", got, runtime.IssuePodContainer)
	}
	offRoles := off.Containers[0]
	if offRoles.RestartPolicy != nil || offRoles.WorkingDir != offLaunch.workspace || slices.Contains(offRoles.Command, "--"+launcher.WorkspaceFlag) {
		t.Fatalf("with the key off the roles container has restartPolicy %v, working directory %q and command %q, want none, %q and no --%s",
			offRoles.RestartPolicy, offRoles.WorkingDir, offRoles.Command, offLaunch.workspace, launcher.WorkspaceFlag)
	}

	if got := containerNames(on.InitContainers); !slices.Equal(got, []string{runtime.IssuePodContainer, initContainer}) {
		t.Fatalf("with the key on the init containers are %v, want [%s %s]", got, runtime.IssuePodContainer, initContainer)
	}
	if got := containerNames(on.Containers); !slices.Equal(got, []string{holdContainer}) {
		t.Fatalf("with the key on the containers are %v, want [%s]", got, holdContainer)
	}
	onRoles := on.InitContainers[0]
	if onRoles.RestartPolicy == nil || *onRoles.RestartPolicy != corev1.ContainerRestartPolicyAlways {
		t.Fatalf("with the key on the roles container's restartPolicy is %v, want Always: a native sidecar", onRoles.RestartPolicy)
	}
	if onRoles.WorkingDir != TreeRoot {
		t.Errorf("with the key on the roles container starts in %q, want %q: the workspace does not exist yet", onRoles.WorkingDir, TreeRoot)
	}
	if want := append(slices.Clone(offRoles.Command), "--"+launcher.WorkspaceFlag, onLaunch.workspace); !slices.Equal(onRoles.Command, want) {
		t.Errorf("with the key on the launcher's command is\n%q\nwant the key-off command and the workspace flag\n%q", onRoles.Command, want)
	}
	same := onRoles
	same.RestartPolicy, same.WorkingDir, same.Command = nil, offRoles.WorkingDir, offRoles.Command
	if !reflect.DeepEqual(same, offRoles) {
		t.Errorf("with the key on the roles container differs from the key-off one beyond restartPolicy, working directory and the flag:\n%+v\nwant\n%+v", same, offRoles)
	}
	if !reflect.DeepEqual(on.InitContainers[1], off.InitContainers[0]) {
		t.Errorf("with the key on workspace-init is\n%+v\nwant the key-off one\n%+v", on.InitContainers[1], off.InitContainers[0])
	}
	if !reflect.DeepEqual(on.Volumes, off.Volumes) {
		t.Errorf("with the key on the pod's volumes differ from the key-off pod's")
	}
	for _, c := range slices.Concat(on.InitContainers, on.Containers) {
		if mounts(c, provisionVolume) != (c.Name == initContainer) {
			t.Errorf("container %s mounts the provisioning Secret %t, want it mounted in %s alone", c.Name, mounts(c, provisionVolume), initContainer)
		}
	}
	if !mounts(on.InitContainers[1], provisionVolume) {
		t.Fatal("the control: workspace-init mounts no provisioning Secret, so the check above proves nothing")
	}
	hold := on.Containers[0]
	for _, name := range []corev1.ResourceName{corev1.ResourceCPU, corev1.ResourceMemory} {
		request, limit := hold.Resources.Requests[name], hold.Resources.Limits[name]
		if limit.Sign() <= 0 || request.Cmp(limit) != 0 {
			t.Errorf("the holder's %s request %s and limit %s, want a positive limit its request equals", name, request.String(), limit.String())
		}
	}
	if hold.Image != onRuntime.image || hold.SecurityContext == nil || !reflect.DeepEqual(hold.SecurityContext, restrictedContainer()) {
		t.Errorf("the holder runs %q under %+v, want the runtime's image under the restricted context", hold.Image, hold.SecurityContext)
	}
	if got, want := builtRoles(on), builtRoles(off); len(want) == 0 || !slices.Equal(got, want) {
		t.Errorf("the roles read off the key-on spec are %v, want the key-off spec's %v", got, want)
	}

	s := onRuntime.sandboxManifest(onLaunch)
	s.Spec.PodTemplate, s.Spec.OperatingMode = onRuntime.podTemplate(onLaunch), modeRunning
	encoded, err := encodeSandbox(s)
	if err != nil {
		t.Fatal(err)
	}
	if found := schemaViolations(wire(t, encoded.Object), sandboxSchema(t), ""); len(found) > 0 {
		t.Fatalf("the key-on manifest has fields the CRD does not declare as sent:\n%s", strings.Join(found, "\n"))
	}
	if reason := legacyIssueSandbox(*encoded, issuePod{}); reason != "" {
		t.Errorf("the boot census refuses the key-on Sandbox:%s", reason)
	}
	bare := encoded.DeepCopy()
	unstructured.RemoveNestedField(bare.Object, "spec", "podTemplate", "spec", "initContainers")
	if reason := legacyIssueSandbox(*bare, issuePod{}); reason == "" {
		t.Error("the census passes a Sandbox whose one container is the holder and whose launcher is nowhere, want it refused: the control for the row above")
	}

	controller := controllerSpec(t)
	if got, want := onRuntime.podTemplate(launchOf(t, onRuntime, controller)), offRuntime.podTemplate(launchOf(t, offRuntime, controller)); !reflect.DeepEqual(got, want) {
		t.Errorf("with the key on the controller's pod is\n%+v\nwant the key-off one\n%+v", got.Spec, want.Spec)
	}
}

// fillBesideSpec is the spec of an issue pod under roles_during_fill, its launcher a sidecar
// unless sidecar is false, for the readings below.
func fillBesideSpec(sidecar bool) corev1.PodSpec {
	roles := corev1.Container{Name: runtime.IssuePodContainer}
	if sidecar {
		roles.RestartPolicy = new(corev1.ContainerRestartPolicyAlways)
	}
	return corev1.PodSpec{InitContainers: []corev1.Container{roles, {Name: initContainer}}, Containers: []corev1.Container{{Name: holdContainer}}}
}

// The ephemeral-storage limit the kubelet evicts a pod for passing counts a sidecar beside every
// container that runs with it: in a pod whose launcher runs beside its workspace-init, the
// launcher's limit and workspace-init's together (they run at once), where today's pod is held to
// the larger of its one container's and its one init container's (they run one after the other).
func TestAFillBesidePodsDiskLimitCountsTheLauncherBesideWorkspaceInit(t *testing.T) {
	t.Parallel()
	disk := func(c *corev1.Container, size string) {
		c.Resources.Limits = corev1.ResourceList{corev1.ResourceEphemeralStorage: resource.MustParse(size)}
	}
	for _, tc := range []struct {
		name    string
		sidecar bool
		want    string
	}{
		{"the launcher beside workspace-init", true, "28Gi"},
		{"today's pod: the launcher after workspace-init", false, "20Gi"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spec := fillBesideSpec(tc.sidecar)
			disk(&spec.InitContainers[0], "20Gi")
			disk(&spec.InitContainers[1], "8Gi")
			if !tc.sidecar {
				spec = corev1.PodSpec{InitContainers: []corev1.Container{spec.InitContainers[1]}, Containers: []corev1.Container{spec.InitContainers[0]}}
			}
			want := resource.MustParse(tc.want)
			if got := specDiskLimit(&corev1.Pod{Spec: spec}); got != want.Value() {
				t.Errorf("specDiskLimit = %d, want %d (%s)", got, want.Value(), tc.want)
			}
		})
	}
}

// In a pod whose launcher runs beside its workspace-init, every reading of workspace-init's own
// status reads as it does in today's pod — a run is provisioning, its first three restarts are the
// pod starting again, its fourth is the pod's death, and the ends a new volume does not cure (exit
// 3, a cause outside the volume, and OOMKilled) are no fault of the volume — while the launcher's
// own status, the sidecar's, is read as the roles container's and never as an init container's:
// it runs for the pod's whole life, so its running is no provisioning, and its crash is no failed
// init. The control row reads the same crash with the launcher an ordinary init container, where
// failedInit names it: that is the reading the sidecar is held out of. The gate the launch holds a
// role's start at (filling) opens only once workspace-init has ended 0.
func TestAFillBesidePodsReadingsOfItsWorkspaceInitAreUnchanged(t *testing.T) {
	t.Parallel()
	running := corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}
	crashLooping := corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}}
	endedWith := func(code int32, reason string) corev1.ContainerState {
		return corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: code, Reason: reason}}
	}
	roles := func(state corev1.ContainerState, restarts int32, last corev1.ContainerState) corev1.ContainerStatus {
		return corev1.ContainerStatus{Name: runtime.IssuePodContainer, State: state, RestartCount: restarts, LastTerminationState: last}
	}
	init := func(state corev1.ContainerState, restarts int32, last corev1.ContainerState) corev1.ContainerStatus {
		return corev1.ContainerStatus{Name: initContainer, State: state, RestartCount: restarts, LastTerminationState: last}
	}
	for _, tc := range []struct {
		name                                string
		sidecar                             bool
		phase                               corev1.PodPhase
		statuses                            []corev1.ContainerStatus
		dead, local, provisions, fills, ups bool
	}{
		{name: "workspace-init runs", sidecar: true, phase: corev1.PodPending,
			statuses:   []corev1.ContainerStatus{roles(running, 0, corev1.ContainerState{}), init(running, 0, corev1.ContainerState{})},
			provisions: true, fills: true, ups: true},
		{name: "workspace-init's third restart", sidecar: true, phase: corev1.PodPending,
			statuses:   []corev1.ContainerStatus{roles(running, 0, corev1.ContainerState{}), init(crashLooping, 3, endedWith(1, "Error"))},
			provisions: true, fills: true, ups: true},
		{name: "workspace-init's fourth restart, exit 1", sidecar: true, phase: corev1.PodPending,
			statuses: []corev1.ContainerStatus{roles(running, 0, corev1.ContainerState{}), init(crashLooping, 4, endedWith(1, "Error"))},
			dead:     true, local: true, fills: true},
		{name: "workspace-init's fourth restart, exit 3 (a cause outside the volume)", sidecar: true, phase: corev1.PodPending,
			statuses: []corev1.ContainerStatus{roles(running, 0, corev1.ContainerState{}), init(crashLooping, 4, endedWith(workspace.InitExitOutsideVolume, "Error"))},
			dead:     true, fills: true},
		{name: "workspace-init's fourth restart, OOMKilled", sidecar: true, phase: corev1.PodPending,
			statuses: []corev1.ContainerStatus{roles(running, 0, corev1.ContainerState{}), init(crashLooping, 4, endedWith(137, "OOMKilled"))},
			dead:     true, fills: true},
		{name: "the launcher crash-loops while workspace-init runs", sidecar: true, phase: corev1.PodPending,
			statuses:   []corev1.ContainerStatus{roles(crashLooping, 2, endedWith(1, "Error")), init(running, 0, corev1.ContainerState{})},
			provisions: true, fills: true, ups: true},
		{name: "control: the same crash with the launcher an ordinary init container", sidecar: false, phase: corev1.PodPending,
			statuses: []corev1.ContainerStatus{roles(crashLooping, 2, endedWith(1, "Error")), init(running, 0, corev1.ContainerState{})},
			dead:     true, local: true, provisions: true, fills: true},
		{name: "workspace-init ended 0, the holder not yet started", sidecar: true, phase: corev1.PodPending,
			statuses: []corev1.ContainerStatus{roles(running, 0, corev1.ContainerState{}), init(endedWith(0, "Completed"), 0, corev1.ContainerState{})}},
		{name: "workspace-init ended 0 in a Running pod", sidecar: true, phase: corev1.PodRunning,
			statuses: []corev1.ContainerStatus{roles(running, 0, corev1.ContainerState{}), init(endedWith(0, "Completed"), 0, corev1.ContainerState{})}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pod := &corev1.Pod{Spec: fillBesideSpec(tc.sidecar), Status: corev1.PodStatus{Phase: tc.phase, InitContainerStatuses: tc.statuses}}
			named, failed := failedInit(pod)
			if (failed != nil) != tc.dead {
				t.Errorf("failedInit = %q, %+v; want the pod dead %t", named, failed, tc.dead)
			}
			if tc.dead && tc.sidecar && named != initContainer {
				t.Errorf("failedInit named %q, want %s", named, initContainer)
			}
			if local, _ := localInitFailure(pod); (local != "") != tc.local {
				t.Errorf("localInitFailure = %q, want a fault of the volume %t", local, tc.local)
			}
			if got := provisioning(pod); got != tc.provisions {
				t.Errorf("provisioning = %t, want %t", got, tc.provisions)
			}
			if got := filling(pod); got != tc.fills {
				t.Errorf("filling = %t, want %t", got, tc.fills)
			}
			if got := settingUp(pod); got != tc.ups {
				t.Errorf("settingUp = %t, want %t", got, tc.ups)
			}
			if got := fillBeside(pod); got != tc.sidecar {
				t.Errorf("fillBeside = %t, want %t", got, tc.sidecar)
			}
			if tc.sidecar {
				if status := containerStatus(pod, runtime.IssuePodContainer); status == nil || !reflect.DeepEqual(*status, tc.statuses[0]) {
					t.Errorf("containerStatus(%s) = %+v, want the sidecar's %+v", runtime.IssuePodContainer, status, tc.statuses[0])
				}
			}
		})
	}
}

// fillingBeside is the status of a pod whose launcher runs beside its workspace-init while the
// workspace fills: Pending, the launcher running, workspace-init running.
func fillingBeside(p *corev1.Pod) {
	running := corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}
	p.Status = corev1.PodStatus{Phase: corev1.PodPending, InitContainerStatuses: []corev1.ContainerStatus{
		{Name: runtime.IssuePodContainer, State: running}, {Name: initContainer, State: running},
	}}
}

// starts is the generation of each start the launcher of token was sent.
func starts(g *rig, token claim.Token) []uint64 {
	var generations []uint64
	for _, frame := range g.sent(token) {
		if start, ok := frame.(shimwire.LauncherStart); ok {
			generations = append(generations, start.Generation)
		}
	}
	return generations
}

// atTheGate waits until the launch of spec into the pod name, whose launcher runs beside its
// workspace-init, has passed its launcher's wait — its launcher connected and ready, and the
// generation's addresses recorded on the Sandbox, which the launch writes after that wait and
// before its gate (relaunch) — and then holds a second, the time a launch with no gate takes many
// times over to send its start, and requires that no start was sent: the launch is held at the gate.
func atTheGate(t *testing.T, g *rig, spec runtime.SpawnSpec, name string) {
	t.Helper()
	slot, ok := spec.Claim.Slot()
	if !ok {
		t.Fatalf("the claim %s names no slot", spec.Claim)
	}
	g.eventually("the launcher of the filling pod connected and ready", func() bool {
		_, ready := g.r.launchers.state(spec.Claim, string(g.pod(name).UID))
		return ready
	})
	g.eventually("the launch past its launcher's wait: its generation's addresses recorded", func() bool {
		s := g.sandbox(name)
		return s != nil && s.Annotations[addressesAnnotation(claim.Role(slot))] != ""
	})
	time.Sleep(time.Second)
	if got := starts(g, spec.Claim); len(got) != 0 {
		t.Fatalf("the launcher was sent the starts %v while workspace-init ran, want none", got)
	}
}

// A launch into a pod whose launcher runs beside its workspace-init gets its launcher connected
// while the workspace fills, and holds the role's start there, past the boot timeout, for as long
// as workspace-init runs: no step of the role that reads the workspace can run before the fill has
// succeeded, since every one of them runs after the start. The pod's workspace is read by no one
// meanwhile. Once workspace-init has ended 0 the start goes out in that same pod, and the claim is
// charged no launch failure.
func TestARoleStartsInAFillBesidePodOnlyOnceItsWorkspaceInitEndsZero(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withTestBootTimeout(), withOptions(func(o *Options) { o.RolesDuringFill = true }))
	g.autoStart.Store(false)
	spec := workerSpec(t)
	result := make(chan error, 1)
	go func() { _, err := g.r.Spawn(g.ctx, spec); result <- err }()
	name := SandboxName(spec.Claim)
	g.pendingPod(name, fillingBeside)
	if !fillBeside(g.pod(name)) {
		t.Fatalf("the launch built pod %s with init containers %v, want its launcher a sidecar", name, containerNames(g.pod(name).Spec.InitContainers))
	}
	g.launcher(spec.Claim)
	g.eventually("the launcher of the filling pod connected and ready", func() bool {
		_, ready := g.r.launchers.state(spec.Claim, string(g.pod(name).UID))
		return ready
	})

	select {
	case err := <-result:
		t.Fatalf("the launch ended while its pod's workspace-init still ran: %v", err)
	case <-time.After(g.opts.BootTimeout + time.Second):
	}
	if got := starts(g, spec.Claim); len(got) != 0 {
		t.Fatalf("the launcher was sent the starts %v while workspace-init ran, want none", got)
	}
	if _, err := g.r.PodWorkspaceWork(g.ctx, spec.Issue, false, nil); err == nil || !strings.Contains(err.Error(), "has not filled the workspace yet") {
		t.Errorf("PodWorkspaceWork while the workspace fills = %v, want the read refused for the fill", err)
	}

	g.update(g.pod(name), func(p *corev1.Pod) { p.Status = runningStatusOf(p.Spec) })
	select {
	case err := <-result:
		if err != nil {
			t.Fatalf("the launch failed once workspace-init had ended 0: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the launch did not start the role once workspace-init had ended 0")
	}
	if got := starts(g, spec.Claim); len(got) != 1 {
		t.Fatalf("the launcher was sent the starts %v, want the one generation's", got)
	}
}

// A fill-beside pod whose workspace-init fails past its restart grace ends its launch as today's
// pod does, though its launcher connected while workspace-init ran: the launch returns the pod's
// locator with no error and no start sent, the supervisor's probe reads the pod Gone for its
// failed init container, and the volume-fault reading (localInitFailure) holds exit 1 to the
// volume and exit 3 and an OOMKilled end to no fault of it.
func TestAFillBesidePodsFailedProvisionEndsItsLaunchWithNoStart(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		code   int32
		reason string
		local  bool
	}{
		{"exit 1", 1, "Error", true},
		{"exit 3, a cause outside the volume", workspace.InitExitOutsideVolume, "Error", false},
		{"OOMKilled", 137, "OOMKilled", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g := newRig(t, nil, withOptions(func(o *Options) { o.RolesDuringFill = true }))
			g.autoStart.Store(false)
			spec := workerSpec(t)
			type launched struct {
				loc runtime.Locator
				err error
			}
			result := make(chan launched, 1)
			go func() { loc, err := g.r.Spawn(g.ctx, spec); result <- launched{loc, err} }()
			name := SandboxName(spec.Claim)
			g.pendingPod(name, fillingBeside)
			g.launcher(spec.Claim)
			atTheGate(t, g, spec, name)
			g.update(g.pod(name), func(p *corev1.Pod) {
				fillingBeside(p)
				p.Status.InitContainerStatuses[1] = corev1.ContainerStatus{Name: initContainer, RestartCount: initRestartGrace + 1,
					State:                corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}},
					LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: tc.code, Reason: tc.reason}},
				}
			})
			var got launched
			select {
			case got = <-result:
			case <-time.After(30 * time.Second):
				t.Fatal("the launch did not end once workspace-init had failed past its grace")
			}
			if got.err != nil {
				t.Fatalf("the failed provision was answered as a launch failure: %v", got.err)
			}
			if sent := starts(g, spec.Claim); len(sent) != 0 {
				t.Fatalf("the launcher was sent the starts %v, want none: the fill failed", sent)
			}
			obs, err := g.r.Probe(g.ctx, got.loc)
			if err != nil || obs.Kind != runtime.Gone || !g.initFailed(got.loc) {
				t.Fatalf("the probe of the pod reads %+v, %v; want it Gone for its failed init container", obs, err)
			}
			if !strings.Contains(obs.Detail, "init container "+initContainer+" terminated") {
				t.Errorf("the probe's detail %q names no failed %s", obs.Detail, initContainer)
			}
			if local, _ := localInitFailure(g.r.storedPod(name)); (local != "") != tc.local {
				t.Errorf("localInitFailure = %q, want a fault of the volume %t", local, tc.local)
			}
		})
	}
}
