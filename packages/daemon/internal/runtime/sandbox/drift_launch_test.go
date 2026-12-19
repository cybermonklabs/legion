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

// movedControllerReservation is the controller pod's reservation with another CPU request, the
// kind's own and nothing the daemon derives (movedReservation is the issue pod's).
func movedControllerReservation(o *Options) {
	resources := reservations()
	resources.Controller.Requests[corev1.ResourceCPU] = resource.MustParse("5")
	resources.Controller.Limits[corev1.ResourceCPU] = resource.MustParse("5")
	o.Resources = resources
}

// microVMChanged is a microvm project under testMicroVM's block, with edit applied to that block.
func microVMChanged(edit func(*MicroVM)) func(*Options) {
	return func(o *Options) {
		sandboxBlock(SandboxMicroVM)(o)
		edit(o.Sandbox.MicroVM)
	}
}

// A pod no round covers (roundCovers) is replaced by its next launch for every kind of drift, as
// every launch did before the round existed. Every facet of the pod itself but the account reaches
// that launch as a moved address (movedInPod,
// TestTheControllersPodIsNotLeftBehindByAConfigurationItCannotCarry); the kinds of drift that do
// not are the account, which the launch reads itself (accountDrift,
// TestALaunchKeepsAnAccountDriftedPodARoundCoversAndReplacesOneNoRoundCovers), and the shape its
// template was built from — the image, the kind's own reservation, an operator volume or mount,
// the disk size and the sandbox, each a key of podShapeRecord — which the launch reads through the
// same one computation the round's reasons are named from (shapeDrift). Nothing else would:
// PodDrift answers nothing for such a pod, so no round is ever opened over it, and a launch that
// kept it would leave the project controller running for ever in a pod the deployment has moved
// away from, on the image, reservation, volumes, mounts, disk and sandbox it was created with.
//
// The controller's pod runs in the project's sandbox (SandboxConfig.Controller), so the sandbox key
// of its shape moves with the project's type and with the microvm block it runs in, and with
// nothing else: a project moved to microvm has the controller's next launch replace its gVisor pod
// with a microVM one, and a project moved back has it replace its microVM pod with a gVisor one; a
// microvm block or a canary list added to a gVisor project moves nothing, and nor does a change of
// the block's storage class, which the controller's disk is not on (diskSpec), where a change of
// the block's metadata endpoint, runtime class or guest memory replaces a microVM controller's pod.
//
// A launch that installs a stale-plugin pair into such a pod (spec.Plugins, LEGION-164) reads the
// image and the config_digest of its shape alone (podImageDrift, configDigestDrift). A pod built on
// another image is replaced: the install reaches neither the legion launcher that runs as the
// pod's process 1 nor its Oh My Pi, so the launch's agent is started plain in a fresh pod on the
// configured image, whose own plugins are already current, and nothing is installed. A pod built
// under another config_digest is replaced the same way: its role reads through sub_path mounts the
// startup data the deployment replaced, which no install reaches either. A pod whose reservation
// alone moved is kept, as it always was, and the pair is installed into it: the install, not a
// fresh pod, is what brings that agent onto the current plugin. So is a gVisor pod after the
// project moved to microvm on the same image, and on another image that launch replaces it with a
// microVM pod. And a daemon restarted on the configuration its pod was built from replaces nothing
// — the failure that would matter most here, since it would rebuild the controller's pod at every
// launch of it — and nor does one restarted on the same config_digest, or on none where the pod
// was built under one.
func TestALaunchReplacesAPodNoRoundCoversWhoseShapeHasDrifted(t *testing.T) {
	t.Parallel()
	plugins := &runtime.PluginInstall{PiLegion: "9.7.0", PiEnvoy: "9.6.1", Contract: 24}
	for name, tc := range map[string]struct {
		// was is the configuration the controller's pod is built on, testOptions' where nil, and
		// now the one the daemon is restarted on.
		was, now func(*Options)
		plugins  *runtime.PluginInstall
		replaced bool
		// key is the shape the pod the launch leaves is built from: the configuration now reads,
		// in the sandbox the project's type now gives the controller.
		key podShapeKey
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
		"another config_digest": {
			was: withConfigDigest(testConfigDigest), now: withConfigDigest(nextConfigDigest), replaced: true, key: controllerInGVisor,
		},
		"a config_digest supplied over a pod built under none": {
			now: withConfigDigest(testConfigDigest), replaced: true, key: controllerInGVisor,
		},
		"the same config_digest": {
			was: withConfigDigest(testConfigDigest), now: withConfigDigest(testConfigDigest), key: controllerInGVisor,
		},
		"no config_digest supplied over a pod built under one": {
			was: withConfigDigest(testConfigDigest), now: func(*Options) {}, key: controllerInGVisor,
		},
		"an installing launch into a pod under another config_digest": {
			was: withConfigDigest(testConfigDigest), now: withConfigDigest(nextConfigDigest), plugins: plugins, replaced: true, key: controllerInGVisor,
		},
		"an installing launch into a pod under the same config_digest": {
			was: withConfigDigest(testConfigDigest), now: withConfigDigest(testConfigDigest), plugins: plugins, key: controllerInGVisor,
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
				// The launch itself ended the pod it found: the Sandbox names that pod as the one
				// the daemon replaced, the pod of the Sandbox's name is now another, and the claim
				// runs in that one, on the configured image.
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
				// A kept pod's installing launch starts through the install wrapper; a replaced
				// pod's starts the agent plain, since its fresh copies are already current.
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

// The same keys over a pod a round does cover: an issue pod whose shape has moved is kept by every
// launch into it, whatever moved. Every key of the shape but the config_digest drains, so such a
// pod keeps working until a release of it; the config_digest breaks, so the pod's update round
// replaces it, after asking its roles to push, never a launch. This is the direction that must
// never break — replacing an issue pod where it stands ends every role's turn in it and deletes
// the disk they work on, with everything unpushed (INFRA-484) — and the keys beside the image
// reach a launch through nothing but shapeDrift, which a pod a round covers is never read by
// (relaunch, roundCovers). A launch installing a stale-plugin pair into an issue pod on another
// image, or under another config_digest, keeps it too, and installs the pair into it, where the
// same launch into the controller's pod replaces that pod (podImageDrift, configDigestDrift,
// TestALaunchReplacesAPodNoRoundCoversWhoseShapeHasDrifted).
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
		"a config_digest supplied":                         {withConfigDigest(testConfigDigest), nil},
		"an installing launch into a pod on another image": {func(o *Options) { o.Image = nextImage }, plugins},
		"an installing launch under another config_digest": {withConfigDigest(testConfigDigest), plugins},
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
				t.Errorf("Resume replaced the issue pod %s with %s, want it kept: a release or the pod's update round, never a launch, answers the drift of its shape",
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

// An installing launch into the controller's pod reads one key of that pod's shape alone, the
// image it was built from (podImageDrift), and reads it as the data the shape holds: from the
// recorded shape where the template records one, and from the template's own containers where it
// records none, as a Sandbox written before shapes were recorded is compared (templateImageDrift).
// A shape whose other keys alone moved has drifted (podShapeDrift), but not in its image. A
// recorded shape this daemon cannot read names no image, so it answers no image drift either:
// what the launch does with such a pod is keptBy's, which cannot read that record and replaces
// the pod.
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

// The two readers of the controller's pod that do not take its whole shape — its observation
// (movedConfigDigest) and a launch installing a stale-plugin pair (relaunch) — read the
// config_digest that pod was built under as podShapeDrift reads it (configDigestDrift), so the
// observation that relaunches the controller and the launch that replaces its pod never disagree.
// A recorded digest other than the runtime's has drifted, and so has a recorded shape with no
// digest under a runtime that holds one. A runtime that holds none reads no drift whatever the
// pod records, and neither does a template that records no shape or one this daemon cannot read:
// podShapeDrift names no config_digest for either.
func TestConfigDigestDriftReadsTheDigestAPodWasBuiltFrom(t *testing.T) {
	t.Parallel()
	shapeUnder := func(digest string) string {
		t.Helper()
		encoded, err := json.Marshal(podShapeRecord{Image: testImage, Disk: "20Gi", ConfigDigest: digest})
		if err != nil {
			t.Fatal(err)
		}
		return string(encoded)
	}
	recorded := func(held string) *sandbox {
		return &sandbox{Spec: sandboxSpec{PodTemplate: podTemplate{
			Metadata: podMetadata{Annotations: map[string]string{podShapeAnnotation: held}},
		}}}
	}
	unrecorded := &sandbox{Spec: sandboxSpec{PodTemplate: podTemplate{Spec: corev1.PodSpec{
		Containers: []corev1.Container{{Name: podContainer(claim.RoleController), Image: testImage}},
	}}}}
	for name, tc := range map[string]struct {
		s       *sandbox
		now     string
		held    string
		drifted bool
	}{
		"the digest the runtime holds":             {recorded(shapeUnder(testConfigDigest)), testConfigDigest, testConfigDigest, false},
		"another digest":                           {recorded(shapeUnder(testConfigDigest)), nextConfigDigest, testConfigDigest, true},
		"a recorded shape with no digest":          {recorded(shapeUnder("")), testConfigDigest, "", true},
		"a runtime that holds no digest":           {recorded(shapeUnder(testConfigDigest)), "", "", false},
		"no digest on either side":                 {recorded(shapeUnder("")), "", "", false},
		"no recorded shape":                        {unrecorded, testConfigDigest, "", false},
		"a recorded shape this daemon cannot read": {recorded("{not json"), testConfigDigest, "", false},
	} {
		t.Run(name, func(t *testing.T) {
			held, drifted := configDigestDrift(tc.s, tc.now)
			if held != tc.held || drifted != tc.drifted {
				t.Errorf("configDigestDrift = %q, %t, want %q, %t", held, drifted, tc.held, tc.drifted)
			}
			// podShapeDrift against the shape the runtime builds now, which holds tc.now, names a
			// config_digest exactly where configDigestDrift reads one.
			named := slices.ContainsFunc(podShapeDrift(tc.s, shapeUnder(tc.now)), func(r runtime.DriftReason) bool {
				return r.Kind == runtime.DriftConfigDigest
			})
			if named != tc.drifted {
				t.Errorf("podShapeDrift names a config_digest drift: %t, want %t, as configDigestDrift reads it", named, tc.drifted)
			}
		})
	}
}

// A launch into a live drifted pod keeps the pod (relaunch) and starts the role in it. Two of the
// drift facets that reach a round are configuration the role's own start command is built from,
// not only configuration the pod carries: the secrets broker's enrollment, which puts the shim's
// three agent-secrets flags in the start (launcher.go, launcherCommand), and a named role's
// overlay, which puts the file in the generation's PI_CONFIG_FILES (roleOperatorEnv). A pod
// created before either moved carries neither the token volume and key directory those flags name
// nor the mount that overlay file is under, so the role is started against a pod it is not in:
// `legion worker-shim` stats --agent-secrets-key-dir and --pod-token-file and exits 1 when either
// is absent (shim.ReadAgentSecretsFlags), and Oh My Pi refuses to start on a PI_CONFIG_FILES entry
// that is not there.
//
// That process never registers, so its claim never answers the round it was started for, and a
// round waits for every claim of its pod with a session that it asks, a launching claim among
// them (daemon's sessionClaims, roundAsks). The round that would have replaced the pod is
// therefore blocked by the pod it is replacing — a resume or a relaunch starts a claim into that
// pod while the round is open — and only an operator drain ends it, which is the outage this
// issue exists to end.
//
// The launch must therefore not start a role against configuration its pod cannot carry: either it
// starts the role as the pod it is in was built (no new flag, no new overlay), or it does not
// start that role in that pod at all.
func TestARoleStartedInAKeptDriftedPodIsStartedAsItsPodWasBuilt(t *testing.T) {
	t.Parallel()
	const overlay = "/etc/legion-operator-roles/fallback.yml"
	roles := corev1.Volume{Name: "operator-roles", VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{
		LocalObjectReference: corev1.LocalObjectReference{Name: "legion-operator-roles"},
	}}}
	for name, tc := range map[string]struct {
		now func(*Options)
		// check reports what the start names that the pod the role runs in cannot carry.
		check func(t *testing.T, start map[string]string, argv []string, pod *corev1.Pod)
	}{
		"the secrets broker's enrollment": {
			now: func(o *Options) {
				o.AgentSecrets = &AgentSecrets{URL: "https://secrets.internal.example", Audience: "agent-secrets", TokenExpiry: time.Hour}
			},
			check: func(t *testing.T, _ map[string]string, argv []string, pod *corev1.Pod) {
				t.Helper()
				if !slices.Contains(argv, "--agent-secrets-key-dir") {
					return
				}
				held := func(name string) bool {
					return slices.ContainsFunc(pod.Spec.Volumes, func(v corev1.Volume) bool { return v.Name == name })
				}
				if !held(agentSecretsTokenVolume) || !held(roleVolume(claim.SlotVolumeAgentSecretsKey, claim.RoleTester)) {
					t.Errorf("the start names the shim's agent-secrets flags %q, which stat their paths, while the pod it runs in carries neither %s nor %s",
						argv[slices.Index(argv, "--agent-secrets-key-dir"):slices.Index(argv, "--agent-secrets-bin")+2], agentSecretsTokenVolume, roleVolume(claim.SlotVolumeAgentSecretsKey, claim.RoleTester))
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

// A covered issue pod built in gVisor is kept by a launch after its issue goes on the canary list
// (relaunch, roundCovers), and the role that launch starts in it is started as that pod was built:
// by the very start command a configuration that never named the canary sends into that pod.
// Nothing the daemon sends a generation is built from the sandbox — the launcher's --microvm and
// metadata flags and the projected token are the pod's own, fixed when it was created
// (podKind.launcherContainer, workloadIdentityVolumes), and the metadata endpoint's variables are
// the launcher's to set — so a start into the kept gVisor pod names nothing of a microVM. Nor does
// the launch write one onto the pod: it patches no template, so the Sandbox still records the
// gVisor pod it runs, which keeps working until a release of it (the sandbox kind drains), and the
// issue's next pod is built in the microVM.
func TestARoleStartedInAKeptPodWhoseSandboxMovedIsStartedAsItsPodWasBuilt(t *testing.T) {
	t.Parallel()
	// Each start's credential wait follows the runtime's boot timeout (below), so the case runs
	// under the rig's own, what is left of the binary's deadline, and under a fixed one above an
	// hour, which no -timeout the binary runs under changes.
	for name, options := range map[string][]rigOption{
		"under the rig's boot timeout":       nil,
		"under a boot timeout above an hour": {withOptions(func(o *Options) { o.BootTimeout = 2 * time.Hour })},
	} {
		t.Run(name, func(t *testing.T) {
			spec := workerSpec(t)
			// resumed is a resume of the tester at generation 2 into its issue pod, built under no
			// sandbox block, by a daemon restarted with move: what PodDrift read of the pod first,
			// the start command the resume sent, the start bound its launch gave the role launcher
			// (startBound of that Sandbox), the writes it made, and the Sandbox it left.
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
			// The time left when the daemon builds each start varies. Compare the two credentials
			// without that number, after checking each launch supplied a positive wait within its
			// start bound. The wait is the time left to the deadline the wait for the role launcher
			// stopped at (awaitRoleLauncher, passed to writeLaunchCredential): the start bound after
			// that wait began until it first saw the pod provisioning, then no later than the boot
			// timeout after it last saw it (launcherDeadline). Both moments come before the start is
			// built, and the start bound is never below the boot timeout (startBound), so the wait is
			// at most the start bound. A fixed span such as an hour bounds nothing of the launch's:
			// the rig's boot timeout is what is left of the binary's deadline
			// (withWaitsToTheDeadline), above an hour under a longer -timeout and a day under
			// -timeout 0, and the row with a fixed boot timeout puts it at two hours at every run.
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
