package sandbox

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

func movedControllerReservation(o *Options) {
	resources := reservations()
	resources.Controller.Requests[corev1.ResourceCPU] = resource.MustParse("5")
	resources.Controller.Limits[corev1.ResourceCPU] = resource.MustParse("5")
	o.Resources = resources
}

func microVMChanged(edit func(*MicroVM)) func(*Options) {
	return func(o *Options) {
		sandboxBlock(SandboxMicroVM)(o)
		edit(o.Sandbox.MicroVM)
	}
}

func TestALaunchReplacesAPodNoRoundCoversWhoseShapeHasDrifted(t *testing.T) {
	t.Parallel()
	plugins := &runtime.PluginInstall{PiLegion: "9.7.0", PiEnvoy: "9.6.1", Contract: 24}
	for name, tc := range map[string]struct {
		was, now func(*Options)
		plugins  *runtime.PluginInstall
		replaced bool
		key      podShapeKey
	}{
		"the same configuration":   {now: func(*Options) {}, key: controllerInGVisor},
		"another image":            {now: func(o *Options) { o.Image = nextImage }, replaced: true, key: controllerInGVisor},
		"another reservation":      {now: movedControllerReservation, replaced: true, key: controllerInGVisor},
		"an operator volume added": {now: withOperatorVolume, replaced: true, key: controllerInGVisor},
		"an operator mount added":  {now: withOperatorMount, replaced: true, key: controllerInGVisor},
		"another disk size": {
			now: func(o *Options) { o.IssueVolume = resource.MustParse("40Gi") }, replaced: true, key: controllerInGVisor,
		},
		"another leak check manifest digest": {
			now: func(o *Options) {
				o.LeakCheckSetting = leakguard.Setting{Repository: testLeakCheck.Repository, ManifestSHA256: strings.Repeat("7c", 32)}
			},
			replaced: true, key: controllerInGVisor,
		},
		"an installing launch into a pod on another image": {
			now: func(o *Options) { o.Image = nextImage }, plugins: plugins, replaced: true, key: controllerInGVisor,
		},
		"an installing launch into a pod whose reservation alone moved": {
			now: movedControllerReservation, plugins: plugins, key: controllerInGVisor,
		},
		"the project moved from gvisor to microvm": {now: sandboxBlock(SandboxMicroVM), replaced: true, key: controllerInMicroVM},
		"the project moved from microvm back to gvisor": {
			was: sandboxBlock(SandboxMicroVM), now: sandboxBlock(SandboxGVisor), replaced: true, key: controllerInGVisor,
		},
		"a microvm block added to a gvisor project": {now: sandboxBlock(SandboxGVisor), key: controllerInGVisor},
		"a canary list added to a gvisor project": {
			was: sandboxBlock(SandboxGVisor), now: sandboxBlock(SandboxGVisor, testTree), key: controllerInGVisor,
		},
		"microvm.storage_class changed on a microvm project": {
			was: sandboxBlock(SandboxMicroVM), now: microVMChanged(func(m *MicroVM) { m.StorageClass = "example-microvm-ssd" }),
			key: controllerInMicroVM,
		},
		"microvm.runtime_class changed on a microvm project": {
			was: sandboxBlock(SandboxMicroVM), now: microVMChanged(func(m *MicroVM) { m.RuntimeClass = "legion-microvm-roomy" }),
			replaced: true, key: controllerInMicroVM,
		},
		"microvm.default_memory changed on a microvm project": {
			was: sandboxBlock(SandboxMicroVM), now: microVMChanged(func(m *MicroVM) { m.DefaultMemory = 512 }),
			replaced: true, key: controllerInMicroVM,
		},
		"microvm.metadata changed on a microvm project": {
			was: sandboxBlock(SandboxMicroVM),
			now: microVMChanged(func(m *MicroVM) {
				m.Metadata = &MetadataEndpoint{WorkloadPool: "other-project.svc.id.goog", IdentityProvider: testIdentityProvider}
			}),
			replaced: true, key: controllerInMicroVM,
		},
		"an installing launch after the move to microvm on the same image": {
			now: sandboxBlock(SandboxMicroVM), plugins: plugins, key: controllerInMicroVM,
		},
		"an installing launch after the move to microvm on another image": {
			now: func(o *Options) {
				sandboxBlock(SandboxMicroVM)(o)
				o.Image = nextImage
			},
			plugins: plugins, replaced: true, key: controllerInMicroVM,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var options []rigOption
			if tc.was != nil {
				options = append(options, withOptions(tc.was))
			}
			g := newRig(t, nil, options...)
			spec := controllerSpec(t)
			loc := g.spawn(spec)
			r2 := secondRuntime(t, g, tc.now)()
			g.connectRunning(controllerToken, loc.Sandbox.Generation)
			g.eventually("the controller's launcher to report its child to the restarted daemon", func() bool {
				state, connected := r2.launchers.state(controllerToken, loc.Sandbox.PodUID)
				return connected && state.Child != nil
			})
			if drifted := driftOf(t, g, r2, loc); len(drifted) > 0 {
				t.Fatalf("PodDrift = %q of a pod no round covers, want nothing: its launch is what replaces it", drifted)
			}
			shape := func() string {
				return g.sandbox(loc.Sandbox.Name).Spec.PodTemplate.Metadata.Annotations[podShapeAnnotation]
			}
			built := shape()
			want := r2.podShapes[tc.key]
			if want == "" {
				t.Fatalf("the restarted runtime builds no shape for the controller's pod in %s, so no launch could tell it moved", tc.key.sandbox)
			}
			spec.Generation, spec.BootToken, spec.ResumeSessionFile, spec.Plugins = 2, "boot-controller-g2", controllerSession, tc.plugins
			next, err := r2.Resume(g.ctx, &loc, spec)
			if err != nil {
				t.Fatalf("Resume the controller: %v", err)
			}
			if replaced := next.Sandbox.PodUID != loc.Sandbox.PodUID; replaced != tc.replaced {
				t.Fatalf("Resume replaced the controller's pod: %t, want %t (pod %s, then %s)",
					replaced, tc.replaced, loc.Sandbox.PodUID, next.Sandbox.PodUID)
			}
			switch {
			case tc.replaced && shape() != want:
				t.Errorf("the controller's new pod is built from %s, want the configuration as it now reads, %s", shape(), want)
			case !tc.replaced && shape() != built:
				t.Errorf("the kept pod's template records %s, want the shape that pod was built from, %s", shape(), built)
			}
			if tc.replaced {
				if named := g.sandbox(loc.Sandbox.Name).Annotations[displacedAnnotation]; named != loc.Sandbox.PodUID {
					t.Errorf("the Sandbox names %q as the pod the daemon replaced, want the controller's old pod %s", named, loc.Sandbox.PodUID)
				}
				pod := g.pod(loc.Sandbox.Name)
				if pod == nil {
					t.Fatalf("the Sandbox holds no pod, want the new pod %s the controller was resumed in", next.Sandbox.PodUID)
				}
				if string(pod.UID) != next.Sandbox.PodUID {
					t.Fatalf("the Sandbox holds pod %s, want the new pod %s the controller was resumed in, the old %s gone",
						pod.UID, next.Sandbox.PodUID, loc.Sandbox.PodUID)
				}
				if other, drifted := imageDrift(pod, r2.image); drifted {
					t.Errorf("the controller's new pod has a container on image %s, want every container on the configured %s", other, r2.image)
				}
				runtimeClass := gvisor
				if tc.key.sandbox == SandboxMicroVM {
					runtimeClass = r2.sandboxConfig.MicroVM.RuntimeClass
				}
				if got := pod.Spec.RuntimeClassName; got == nil || *got != runtimeClass {
					t.Errorf("the controller's new pod runs under the RuntimeClass %s, want %s", runtimeClassText(got), runtimeClass)
				}
			}
			if tc.plugins != nil {
				start := lastStart(t, g, controllerToken)
				if start.Generation != spec.Generation {
					t.Fatalf("the controller's last start is generation %d, want this launch's %d", start.Generation, spec.Generation)
				}
				i := slices.Index(start.Argv, "--")
				if i < 0 || i+1 >= len(start.Argv) {
					t.Fatalf("the installing launch's argv %q names no command after --", start.Argv)
				}
				switch wrapped := start.Argv[i+1] == "/bin/sh"; {
				case tc.replaced && wrapped:
					t.Errorf("the controller's pod replaced for its image was started through the install wrapper, want the plain agent: argv %q", start.Argv)
				case !tc.replaced && !wrapped:
					t.Errorf("the controller's kept pod was started plain, want the install wrapper: argv %q", start.Argv)
				}
			}
		})
	}
}

func TestALaunchKeepsAnIssuePodWhateverOfItsShapeMoved(t *testing.T) {
	t.Parallel()
	plugins := &runtime.PluginInstall{PiLegion: "9.7.0", PiEnvoy: "9.6.1", Contract: 24}
	for name, tc := range map[string]struct {
		now     func(*Options)
		plugins *runtime.PluginInstall
	}{
		"another image":                                    {func(o *Options) { o.Image = nextImage }, nil},
		"another reservation":                              {movedReservation, nil},
		"an operator volume added":                         {withOperatorVolume, nil},
		"an operator mount added":                          {withOperatorMount, nil},
		"another disk size":                                {func(o *Options) { o.IssueVolume = resource.MustParse("40Gi") }, nil},
		"an installing launch into a pod on another image": {func(o *Options) { o.Image = nextImage }, plugins},
	} {
		t.Run(name, func(t *testing.T) {
			g := newRig(t, nil)
			spec := workerSpec(t)
			loc := g.spawn(spec)
			r2 := secondRuntime(t, g, tc.now)()
			g.connectRunning(workerToken, loc.Sandbox.Generation)
			g.eventually("the tester's launcher to report its child to the restarted daemon", func() bool {
				state, connected := r2.launchers.state(workerToken, loc.Sandbox.PodUID)
				return connected && state.Child != nil
			})
			if drifted := driftOf(t, g, r2, loc); len(drifted) == 0 {
				t.Fatalf("PodDrift of the issue pod is empty, so this case proves nothing: its round is what replaces it")
			}
			spec.Generation, spec.BootToken, spec.ResumeSessionFile, spec.Plugins = 2, "boot-tester-g2", resumeSession, tc.plugins
			next, err := r2.Resume(g.ctx, &loc, spec)
			if err != nil {
				t.Fatalf("Resume the tester: %v", err)
			}
			if next.Sandbox.PodUID != loc.Sandbox.PodUID {
				t.Errorf("Resume replaced the issue pod %s with %s, want it kept: drift of its shape drains",
					loc.Sandbox.PodUID, next.Sandbox.PodUID)
			}
			if tc.plugins != nil {
				start := lastStart(t, g, workerToken)
				if start.Generation != spec.Generation {
					t.Fatalf("the tester's last start is generation %d, want this launch's %d", start.Generation, spec.Generation)
				}
				if i := slices.Index(start.Argv, "--"); i < 0 || i+1 >= len(start.Argv) || start.Argv[i+1] != "/bin/sh" {
					t.Errorf("the installing launch into the kept issue pod started %q, want the install wrapper", start.Argv)
				}
			}
		})
	}
}

func TestPodImageDriftReadsTheImageAPodWasBuiltFrom(t *testing.T) {
	t.Parallel()
	shapeOn := func(image, cpu string) string {
		t.Helper()
		encoded, err := json.Marshal(podShapeRecord{
			Image:     image,
			Resources: corev1.ResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse(cpu)}},
			Disk:      "20Gi",
		})
		if err != nil {
			t.Fatal(err)
		}
		return string(encoded)
	}
	want := shapeOn(testImage, "1")
	recorded := func(held string) *sandbox {
		return &sandbox{Spec: sandboxSpec{PodTemplate: podTemplate{
			Metadata: podMetadata{Annotations: map[string]string{podShapeAnnotation: held}},
		}}}
	}
	unrecorded := func(image string) *sandbox {
		return &sandbox{Spec: sandboxSpec{PodTemplate: podTemplate{Spec: corev1.PodSpec{
			InitContainers: []corev1.Container{{Name: initContainer, Image: testImage}},
			Containers:     []corev1.Container{{Name: runtime.IssuePodContainer, Image: image}},
		}}}}
	}
	for name, tc := range map[string]struct {
		s     *sandbox
		image bool
		shape bool
	}{
		"the shape a pod is built from now":                  {recorded(want), false, false},
		"a recorded shape on another image":                  {recorded(shapeOn(nextImage, "1")), true, true},
		"a recorded shape whose reservation alone moved":     {recorded(shapeOn(testImage, "5")), false, true},
		"no recorded shape and a template on another image":  {unrecorded(nextImage), true, true},
		"no recorded shape and a template on the same image": {unrecorded(testImage), false, false},
		"a recorded shape this daemon cannot read":           {recorded("{not json"), false, true},
	} {
		t.Run(name, func(t *testing.T) {
			if got := podImageDrift(tc.s, want); got != tc.image {
				t.Errorf("podImageDrift = %t, want %t", got, tc.image)
			}
			if got := len(podShapeDrift(tc.s, want)) > 0; got != tc.shape {
				t.Errorf("podShapeDrift names a drift: %t, want %t, so the case is not the one its name says", got, tc.shape)
			}
		})
	}
}

func TestARoleStartedInAKeptDriftedPodIsStartedAsItsPodWasBuilt(t *testing.T) {
	t.Parallel()
	const overlay = "/etc/legion-operator-roles/fallback.yml"
	roles := corev1.Volume{Name: "operator-roles", VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{
		LocalObjectReference: corev1.LocalObjectReference{Name: "legion-operator-roles"},
	}}}
	for name, tc := range map[string]struct {
		now   func(*Options)
		check func(t *testing.T, start map[string]string, argv []string, pod *corev1.Pod)
	}{
		"the secrets broker's enrollment": {
			now: func(o *Options) {
				o.AgentSecrets = &AgentSecrets{URL: "https://secrets.internal.example", Audience: "agent-secrets", TokenExpiry: time.Hour}
			},
			check: func(t *testing.T, _ map[string]string, argv []string, pod *corev1.Pod) {
				t.Helper()
				worker := containerNamed(t, pod.Spec, workerContainer)
				if slices.ContainsFunc(worker.VolumeMounts, func(m corev1.VolumeMount) bool { return m.MountPath == AgentSecretsTokenDir }) {
					t.Fatal("the kept pod mounts a broker token; this case must start in an unenrolled pod")
				}
				for _, flag := range []string{"--agent-secrets-key-dir", "--pod-token-file", "--agent-secrets-bin"} {
					if slices.Contains(argv, flag) {
						t.Errorf("the resumed role in an unenrolled pod got %s: %q", flag, argv)
					}
				}
			},
		},
		"a named role's overlay": {
			now: func(o *Options) {
				o.Pod.Volumes = append(o.Pod.Volumes, roles)
				o.Pod.VolumeMounts = append(o.Pod.VolumeMounts, corev1.VolumeMount{Name: roles.Name, MountPath: "/etc/legion-operator-roles", ReadOnly: true})
				o.RoleConfigFiles = map[claim.Role][]string{claim.RoleTester: {overlay}}
			},
			check: func(t *testing.T, env map[string]string, _ []string, pod *corev1.Pod) {
				t.Helper()
				if !strings.Contains(env["PI_CONFIG_FILES"], overlay) {
					return
				}
				if !slices.ContainsFunc(containerNamed(t, pod.Spec, workerContainer).VolumeMounts, func(m corev1.VolumeMount) bool { return m.Name == roles.Name }) {
					t.Errorf("the start's PI_CONFIG_FILES is %q, on which Oh My Pi refuses to start, while the pod it runs in does not mount %s",
						env["PI_CONFIG_FILES"], roles.Name)
				}
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			g := newRig(t, nil)
			spec := workerSpec(t)
			loc := g.spawn(spec)
			r2 := secondRuntime(t, g, tc.now)()
			g.connectRunning(workerToken, loc.Sandbox.Generation)
			g.eventually("the tester's launcher to report its child to the restarted daemon", func() bool {
				state, connected := r2.launchers.state(workerToken, loc.Sandbox.PodUID)
				return connected && state.Child != nil
			})
			if drifted := driftOf(t, g, r2, loc); len(drifted) == 0 {
				t.Fatalf("the pod has drifted from nothing, so this case proves nothing")
			}
			spec.Generation, spec.BootToken, spec.ResumeSessionFile = 2, "boot-tester-g2", resumeSession
			kept, err := r2.Resume(g.ctx, &loc, spec)
			if err != nil {
				t.Fatalf("Resume: %v", err)
			}
			if kept.Sandbox.PodUID != loc.Sandbox.PodUID {
				t.Fatalf("Resume replaced the drifted pod; this case is about the pod a launch keeps")
			}
			start := lastStart(t, g, workerToken)
			tc.check(t, startEnv(start), start.Argv, g.pod(loc.Sandbox.Name))
		})
	}
}

func TestARoleStartedInAKeptPodWhoseSandboxMovedIsStartedAsItsPodWasBuilt(t *testing.T) {
	t.Parallel()
	for name, options := range map[string][]rigOption{
		"under the rig's boot timeout":       nil,
		"under a boot timeout above an hour": {withOptions(func(o *Options) { o.BootTimeout = 2 * time.Hour })},
	} {
		t.Run(name, func(t *testing.T) {
			spec := workerSpec(t)
			resumed := func(move func(*Options)) (drifted []string, start shimwire.LauncherStart, bound time.Duration, writes []action, s *sandbox) {
				t.Helper()
				g := newRig(t, nil, options...)
				loc := g.spawn(spec)
				r2 := restartedOver(t, g, loc, move)
				drifted = driftOf(t, g, r2, loc)
				g.clearActions()
				next := spec
				next.Generation, next.BootToken, next.ResumeSessionFile = 2, "boot-tester-g2", resumeSession
				kept, err := r2.Resume(g.ctx, &loc, next)
				if err != nil {
					t.Fatalf("Resume: %v", err)
				}
				if kept.Sandbox.PodUID != loc.Sandbox.PodUID {
					t.Fatalf("Resume replaced the tester's pod %s with %s, want it kept", loc.Sandbox.PodUID, kept.Sandbox.PodUID)
				}
				s = g.sandbox(loc.Sandbox.Name)
				return drifted, startSent(t, g, 2), r2.startBound(s), g.writes(), s
			}
			_, built, builtBound, _, unmoved := resumed(func(*Options) {})
			drifted, start, movedBound, writes, s := resumed(sandboxBlock(SandboxGVisor, testTree))
			if want := "sandbox null, now " + testMicroVMSandboxShape; !slices.Equal(drifted, []string{want}) {
				t.Fatalf("PodDrift = %q, want %q alone, or this case proves nothing", drifted, want)
			}
			for _, sent := range []struct {
				start *shimwire.LauncherStart
				bound time.Duration
			}{{&start, movedBound}, {&built, builtBound}} {
				if sent.start.GitHubCredential == nil {
					t.Fatal("the start into a kept pod named no credential")
				}
				if wait := time.Duration(sent.start.GitHubCredential.WaitMs) * time.Millisecond; wait <= 0 || wait > sent.bound {
					t.Fatalf("the start's credential wait is %s, want a positive wait within its launch's start bound of %s", wait, sent.bound)
				}
				credential := *sent.start.GitHubCredential
				credential.WaitMs = 0
				sent.start.GitHubCredential = &credential
			}
			if !reflect.DeepEqual(start, built) {
				t.Errorf("the start into the kept gVisor pod is\n%+v\nwant the one a configuration naming no canary sends\n%+v", start, built)
			}
			for _, write := range writes {
				if write.resource == "sandboxes" && strings.Contains(write.patch, "/spec/podTemplate") {
					t.Errorf("the launch into the kept pod patched its Sandbox's template: %s", write.patch)
				}
			}
			if !reflect.DeepEqual(s.Spec.PodTemplate, unmoved.Spec.PodTemplate) {
				t.Errorf("the kept pod's Sandbox records the template\n%+v\nwant the gVisor one it was built from\n%+v", s.Spec.PodTemplate, unmoved.Spec.PodTemplate)
			}
		})
	}
}

func TestARoleStartedInAKeptMicroVMPodWhoseSandboxMovedKeepsTheNativeCheckoutView(t *testing.T) {
	t.Parallel()
	spec := workerSpec(t)
	resumed := func(move func(*Options)) (drifted []string, shim []string) {
		t.Helper()
		g := newRig(t, nil, withOptions(sandboxBlock(SandboxGVisor, testTree)))
		loc := g.spawn(spec)
		r2 := restartedOver(t, g, loc, move)
		drifted = driftOf(t, g, r2, loc)
		next := spec
		next.Generation, next.BootToken, next.ResumeSessionFile = 2, "boot-tester-g2", resumeSession
		kept, err := r2.Resume(g.ctx, &loc, next)
		if err != nil {
			t.Fatalf("Resume: %v", err)
		}
		if kept.Sandbox.PodUID != loc.Sandbox.PodUID {
			t.Fatalf("Resume replaced the tester's pod %s with %s, want it kept", loc.Sandbox.PodUID, kept.Sandbox.PodUID)
		}
		start := startSent(t, g, 2)
		dash := slices.Index(start.Argv, "--")
		if dash < 0 {
			t.Fatalf("the start delimits no shim arguments: %q", start.Argv)
		}
		return drifted, start.Argv[:dash]
	}
	_, unmoved := resumed(sandboxBlock(SandboxGVisor, testTree))
	if !slices.Contains(unmoved, "--native-codegraph-retirement") {
		t.Fatalf("the start into a kept microVM pod under its own configuration has shim arguments %q, want the native checkout view, or this case proves nothing", unmoved)
	}
	drifted, moved := resumed(func(*Options) {})
	if want := "sandbox " + testMicroVMSandboxShape + ", now null"; !slices.Equal(drifted, []string{want}) {
		t.Fatalf("PodDrift = %q, want %q alone, or this case proves nothing", drifted, want)
	}
	if !slices.Equal(moved, unmoved) {
		t.Errorf("the start into the kept microVM pod after its configuration moved to gVisor has shim arguments\n%q\nwant the ones the pod was built for\n%q", moved, unmoved)
	}
}
