package sandbox

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/tools/cache"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

const testWorkDiskImage = "registry.example.com/legion/workdisk@sha256:2d10089a0000000000000000000000000000000000000000000000000000beef"
const testWorkDiskWorkerImage = "registry.example.com/legion/worker@sha256:3d10089a0000000000000000000000000000000000000000000000000000beef"

func TestIssueBlockWorkRender(t *testing.T) {
	vm := testMicroVM()
	vm.BlockWork = &BlockWork{Image: testWorkDiskImage, WorkerImage: testWorkDiskWorkerImage, Issues: []string{rootSpec(t).Issue}}
	r := sandboxRuntime(t, SandboxConfig{Type: SandboxMicroVM, MicroVM: vm})
	r.sandboxes = cache.NewSharedIndexInformer(nil, nil, 0, nil)
	l := launchOf(t, r, rootSpec(t))
	l.workDiskNonce = "d5c26e72-8e0d-4401-8ad9-62c980d5d94b"
	got := r.sandboxManifest(l)
	if len(got.Spec.VolumeClaimTemplates) != 0 {
		t.Fatal("a block claim must be pod-owned")
	}
	p := got.Spec.PodTemplate
	if p.Metadata.Annotations["legion.dev/workdisk-format"] != l.workDiskNonce {
		t.Fatal("the pod has no format authorization for its new claim")
	}
	found := slices.IndexFunc(p.Spec.Volumes, func(v corev1.Volume) bool { return v.Name == "issue" })
	if found < 0 {
		t.Fatal("missing pod-owned issue volume")
	}
	v := p.Spec.Volumes[found]
	if v.Ephemeral == nil || v.Ephemeral.VolumeClaimTemplate == nil || v.Ephemeral.VolumeClaimTemplate.Spec.VolumeMode == nil || *v.Ephemeral.VolumeClaimTemplate.Spec.VolumeMode != corev1.PersistentVolumeBlock {
		t.Fatalf("issue isn't an inline Block claim: %#v", v)
	}
	if !slices.ContainsFunc(p.Spec.Volumes, func(v corev1.Volume) bool {
		return v.Name == "work-mount" && v.EmptyDir != nil && v.EmptyDir.Medium == corev1.StorageMediumMemory &&
			v.EmptyDir.SizeLimit != nil && v.EmptyDir.SizeLimit.Equal(resource.MustParse("16Mi"))
	}) {
		t.Fatal("the mount placeholder can hold workspace or toolchain writes when ext4 does not propagate")
	}
	init := p.Spec.InitContainers
	for _, containers := range [][]corev1.Container{init, p.Spec.Containers} {
		for _, c := range containers {
			if len(c.VolumeDevices) != 0 && c.RestartPolicy != nil {
				t.Errorf("%s holds the Block device and restarts: under Kata a restarted container cannot attach the disk again", c.Name)
			}
		}
	}
	if len(init) != 4 || init[0].Name != "workdisk-mount" || init[1].Name != "workdisk" || init[2].Name != initContainer || init[3].Name != "workdisk-seed" {
		t.Fatalf("expected mount, fill sidecar, checkout, then seed before launcher: %#v", init)
	}
	mount := init[0]
	if !slices.Equal(mount.VolumeDevices, []corev1.VolumeDevice{{Name: "issue", DevicePath: "/dev/work-disk"}}) || mount.Image != testWorkDiskImage ||
		mount.SecurityContext.Privileged == nil || !*mount.SecurityContext.Privileged || mount.StartupProbe != nil || mount.RestartPolicy != nil ||
		!slices.Equal(mount.Command, []string{"/usr/local/bin/workdisk", "issue"}) {
		t.Fatalf("unexpected one-shot workdisk mount: %#v", mount)
	}
	fill := init[1]
	if len(fill.VolumeDevices) != 0 || fill.Image != testWorkDiskImage || fill.RestartPolicy == nil || *fill.RestartPolicy != corev1.ContainerRestartPolicyAlways ||
		!reflect.DeepEqual(fill.SecurityContext, restrictedContainer()) ||
		!slices.Equal(fill.Command, []string{"/usr/local/bin/workdisk", "fill"}) ||
		!slices.ContainsFunc(fill.Env, func(e corev1.EnvVar) bool {
			return e.Name == "WORKDISK_POD_UID" && e.ValueFrom != nil && e.ValueFrom.FieldRef != nil && e.ValueFrom.FieldRef.FieldPath == "metadata.uid"
		}) ||
		!reflect.DeepEqual(fill.VolumeMounts, []corev1.VolumeMount{{Name: "work-mount", MountPath: "/work", MountPropagation: new(corev1.MountPropagationHostToContainer)}}) {
		t.Fatalf("unexpected workdisk fill sidecar: %#v", fill)
	}
	if len(init[3].VolumeDevices) != 0 || init[3].SecurityContext.Privileged != nil || init[3].Image != p.Spec.Containers[0].Image {
		t.Fatalf("Lean seed should use only the ordinary worker image and its propagated mount: %#v", init[3])
	}
	if p.Spec.Containers[0].Image != testWorkDiskWorkerImage || p.Spec.Containers[0].Command[0] != "/usr/local/libexec/legion-workdisk-launcher" {
		t.Error("the selected worker does not run the first-build log relay")
	}
	for _, c := range []corev1.Container{init[2], p.Spec.Containers[0]} {
		if !slices.ContainsFunc(c.VolumeMounts, func(m corev1.VolumeMount) bool {
			return m.Name == "work-mount" && m.MountPath == TreeRoot && m.MountPropagation != nil && *m.MountPropagation == corev1.MountPropagationHostToContainer
		}) {
			t.Errorf("%s's project does not receive the ext4 mount", c.Name)
		}
		if len(c.VolumeDevices) != 0 {
			t.Errorf("%s sees a raw disk", c.Name)
		}
	}
	if !slices.ContainsFunc(p.Spec.Containers[0].Env, func(e corev1.EnvVar) bool { return e.Name == "ELAN_HOME" && e.Value == "/work/.legion-lean/elan" }) {
		t.Error("launcher does not select the complete copied Elan home")
	}
	if waited := r.startBound(&got) - r.bootTimeout; waited < 85*time.Second {
		t.Errorf("Lean seed gets %s in its startup budget, need at least the measured 85s", waited)
	}
	if got, want := r.tryBound(l), r.launchBound+2*workDiskSeedDeadline; got != want {
		t.Errorf("selected issue launch bound is %s, want %s", got, want)
	}
}

func TestIssueBlockWorkLeavesOtherPodsIdentical(t *testing.T) {
	for _, kept := range []bool{false, true} {
		vm := testMicroVM()
		vm.KeepVolume = kept
		off := sandboxRuntime(t, SandboxConfig{Type: SandboxMicroVM, MicroVM: vm})
		selected := *vm
		selected.BlockWork = &BlockWork{Image: testWorkDiskImage, Issues: []string{"ACME-9999"}}
		if kept {
			selected.BlockWork.Issues = nil
		}
		on := sandboxRuntime(t, SandboxConfig{Type: SandboxMicroVM, MicroVM: &selected})
		off.sandboxes = cache.NewSharedIndexInformer(nil, nil, 0, nil)
		on.sandboxes = cache.NewSharedIndexInformer(nil, nil, 0, nil)
		for _, s := range []podKind{issuePod{}, controllerPod{}} {
			spec := rootSpec(t)
			if _, controller := s.(controllerPod); controller {
				spec = controllerSpec(t)
			}
			onLaunch, offLaunch := launchOf(t, on, spec), launchOf(t, off, spec)
			if got, want := on.tryBound(onLaunch), off.tryBound(offLaunch); got != want {
				t.Errorf("%T with retention %t gets %s to launch outside the selection, want %s", s, kept, got, want)
			}
			if got, want := on.sandboxManifest(onLaunch), off.sandboxManifest(offLaunch); !reflect.DeepEqual(got, want) {
				t.Errorf("%T with retention %t changes outside the selection", s, kept)
			}
		}
	}
}

func TestIssueBlockWorkImagesInInventoryAndResume(t *testing.T) {
	spec := rootSpec(t)
	vm := testMicroVM()
	vm.BlockWork = &BlockWork{Image: testWorkDiskImage, WorkerImage: testWorkDiskWorkerImage, Issues: []string{spec.Issue}}
	selected := SandboxConfig{Type: SandboxMicroVM, MicroVM: vm}
	unselectedVM := *vm
	unselectedVM.BlockWork = &BlockWork{Image: testWorkDiskImage, WorkerImage: testWorkDiskWorkerImage, Issues: []string{"ACME-9999"}}
	unselected := SandboxConfig{Type: SandboxMicroVM, MicroVM: &unselectedVM}
	defaultWorkerVM := *vm
	defaultWorkerVM.BlockWork = &BlockWork{Image: testWorkDiskImage}
	defaultWorker := SandboxConfig{Type: SandboxMicroVM, MicroVM: &defaultWorkerVM}
	disabled := SandboxConfig{Type: SandboxMicroVM, MicroVM: testMicroVM()}

	for _, tc := range []struct {
		name, changedContainer string
		before, after          SandboxConfig
		projectImage           string
		other, expected        string
	}{
		{name: "selected worker pin across a project image change", before: selected, after: selected, projectImage: nextImage},
		{name: "Block without a worker override", before: defaultWorker, after: defaultWorker, projectImage: testImage},
		{name: "an ordinary Pod survives selection", before: unselected, after: selected, projectImage: testImage},
		{name: "an ordinary Pod keeps checking checkout", before: unselected, after: selected, projectImage: testImage,
			changedContainer: initContainer, other: nextImage, expected: testImage},
		{name: "a Block launcher uses another image", before: selected, after: selected, projectImage: testImage,
			changedContainer: runtime.IssuePodContainer, other: nextImage, expected: testWorkDiskWorkerImage},
		{name: "Block checkout uses another image", before: selected, after: selected, projectImage: testImage,
			changedContainer: initContainer, other: nextImage, expected: testWorkDiskWorkerImage},
		{name: "Block seed uses another image", before: selected, after: selected, projectImage: testImage,
			changedContainer: workDiskSeed, other: nextImage, expected: testWorkDiskWorkerImage},
		{name: "the mount uses an older reviewed image", before: selected, after: selected, projectImage: testImage,
			changedContainer: workDiskMounter, other: nextImage, expected: testWorkDiskImage},
		{name: "the fill sidecar uses an older reviewed image", before: selected, after: selected, projectImage: testImage,
			changedContainer: workDiskFill, other: nextImage, expected: testWorkDiskImage},
		{name: "a Block Pod survives deselection with its pin now the project image", before: selected, after: unselected, projectImage: testWorkDiskWorkerImage},
		{name: "a Block Pod survives deselection with a different project image", before: selected, after: unselected, projectImage: nextImage,
			other: testWorkDiskWorkerImage, expected: nextImage},
		{name: "a Block Pod survives disabling with a different project image", before: selected, after: disabled, projectImage: nextImage,
			other: testWorkDiskWorkerImage, expected: nextImage},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := sandboxRuntime(t, tc.before, func(o *Options) {
				o.Contracts = resumeInCWDContracts
				o.Contracts.Daemon = o.Contracts.ResumeInCWD - 1
			})
			s := before.sandboxManifest(launchOf(t, before, spec))
			s.UID = "sandbox-before-restart"
			s.Spec.OperatingMode = modeRunning
			u, err := encodeSandbox(s)
			if err != nil {
				t.Fatal(err)
			}
			pod := podObject(s.Name, "pod-before-restart", string(s.UID), s.Labels, corev1.PodStatus{Phase: corev1.PodRunning})
			pod.Spec = *s.Spec.PodTemplate.Spec.DeepCopy()
			if tc.changedContainer != "" {
				changed := false
				for _, containers := range [][]corev1.Container{pod.Spec.InitContainers, pod.Spec.Containers} {
					for i := range containers {
						if containers[i].Name == tc.changedContainer {
							containers[i].Image = nextImage
							changed = true
						}
					}
				}
				if !changed {
					t.Fatalf("Pod has no %q container to change", tc.changedContainer)
				}
			}
			logs := &logBuffer{}
			g := newRig(t, []k8sruntime.Object{u, pod}, withoutController(), withLog(logs), withOptions(func(o *Options) {
				o.Image = tc.projectImage
				o.Sandbox = tc.after
				o.Contracts = resumeInCWDContracts
			}))
			if hasIssueBlockWork(&pod.Spec) && slices.Contains([]string{initContainer, workDiskSeed, workDiskMounter, workDiskFill}, tc.changedContainer) {
				g.r.warnPodDrift(u)
				want := "container " + tc.changedContainer + " runs image " + tc.other + ", the configured image is " + tc.expected
				if logged := logs.String(); !strings.Contains(logged, want) {
					t.Errorf("image drift logged %q, want %q", logged, want)
				}
			}
			listed, err := g.r.ProjectSandboxes(g.ctx)
			if err != nil || len(listed) != 1 {
				t.Fatalf("project inventory = %+v, %v, want one Sandbox", listed, err)
			}
			if listed[0].PodUID != string(pod.UID) || listed[0].ConfiguredImage != (tc.other == "") {
				t.Errorf("project inventory = %+v, want Pod %s and configured image %t", listed[0], pod.UID, tc.other == "")
			}
			l := launchOf(t, g.r, resumedFromFile(spec))
			if got := g.r.supersededDisk(&s, l); got != "" {
				t.Errorf("the existing Pod's disk would be replaced: %s", got)
			}
			var wantShapeDrift []runtime.DriftKind
			if tc.projectImage != testImage {
				wantShapeDrift = []runtime.DriftKind{runtime.DriftImage}
			}
			if got := g.r.shapeDrift(&s, l.shapeKey()).Kinds(); !slices.Equal(got, wantShapeDrift) {
				t.Errorf("Pod shape drift = %v, want %v", got, wantShapeDrift)
			}
			err = g.r.resumeDirectoryUnknown(l, &s, pod)
			if tc.other == "" || tc.changedContainer == workDiskMounter || tc.changedContainer == workDiskFill {
				if err != nil {
					t.Errorf("resume on the configured worker image was refused: %v", err)
				}
			} else if !errors.Is(err, runtime.ErrResumeDirectoryUnknown) ||
				!strings.Contains(err.Error(), "runs image "+tc.other+", not the configured "+tc.expected) {
				t.Errorf("resume compatibility = %v, want refusal naming worker image %s and configured image %s", err, tc.other, tc.expected)
			}
		})
	}
}

func TestIssueBlockWorkReservesItsVolumesAndMount(t *testing.T) {
	for _, tc := range []struct {
		name, volume, mount, want string
	}{
		{"mount placeholder", "work-mount", "", "work-mount"},
		{"helper state", "workdisk-state", "", "workdisk-state"},
		{"work mount", "operator", "/work", "/work"},
		{"under work", "operator", "/work/extra", "/work"},
		{"unrelated path", "operator", "/workshop", ""},
		{"over the Block work launcher", "operator", "/usr/local/libexec", "/usr/local/libexec/legion-workdisk-launcher"},
		{"at the Lean seed tool", "operator", "/usr/local/libexec/legion-seed-lean", "/usr/local/libexec/legion-seed-lean"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts := goldenOptions()
			opts.Pod.Volumes = append(opts.Pod.Volumes, corev1.Volume{
				Name: tc.volume, VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}},
			})
			if tc.mount != "" {
				opts.Pod.VolumeMounts = append(opts.Pod.VolumeMounts, corev1.VolumeMount{Name: tc.volume, MountPath: tc.mount})
			}
			opts.Sandbox = SandboxConfig{Type: SandboxMicroVM, MicroVM: testMicroVM()}
			if _, err := configure(opts); err != nil {
				t.Fatalf("ordinary issue Pod refused the operator's volume or mount: %v", err)
			}
			opts.Sandbox.MicroVM.BlockWork = &BlockWork{Image: testWorkDiskImage}
			_, err := configure(opts)
			if tc.want == "" && err != nil {
				t.Fatalf("Block work refused an unrelated mount: %v", err)
			}
			if tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Errorf("Block work accepted an operator volume or mount collision at %s: %v", tc.want, err)
			}
		})
	}
}

func TestIssueBlockWorkRefusesAnIssueOfAVirtualRepository(t *testing.T) {
	spec := rootSpec(t)
	virtual := testVirtual()
	virtual.Issues = nil
	virtual.Repositories = []string{spec.Repository.String()}
	for _, issues := range [][]string{nil, {spec.Issue}, {"ACME-9999"}} {
		vm := testMicroVM()
		vm.BlockWork = &BlockWork{Image: testWorkDiskImage, Issues: issues}
		r := sandboxRuntime(t, SandboxConfig{Type: SandboxMicroVM, MicroVM: vm, Virtual: virtual})
		got, err := r.prepare(spec)
		if slices.Contains(issues, "ACME-9999") {
			if err != nil || got.virtual == nil {
				t.Errorf("unselected issue %s did not keep its virtual workspace: %v", spec.Issue, err)
			}
		} else if err == nil || !strings.Contains(err.Error(), "virtual workspace") {
			t.Errorf("issue %s selected for Block work and a virtual workspace was not refused: %v", spec.Issue, err)
		}
	}
	// The config check loads a named Block issue beside virtual repositories, as main does. The
	// launch keeps Block work for an issue whose repository no virtual workspace selects.
	other := testVirtual()
	other.Issues = nil
	other.Repositories = []string{"example/other"}
	vm := testMicroVM()
	vm.BlockWork = &BlockWork{Image: testWorkDiskImage, Issues: []string{spec.Issue}}
	r := sandboxRuntime(t, SandboxConfig{Type: SandboxMicroVM, MicroVM: vm, Virtual: other})
	if got, err := r.prepare(spec); err != nil || got.virtual != nil || got.blockWork() == nil {
		t.Errorf("issue %s of a repository that no virtual workspace selects = virtual %v, Block work %v, %v; want Block work only", spec.Issue, got.virtual, got.blockWork(), err)
	}
}

// TestIssueBlockWorkRefusesAnIssueThatLatticeSelects: the config check cannot see an issue's
// repository, so a named Block issue beside a repository-wide Lattice selection loads. The launch
// refuses the issue when its repository is a Lattice repository, and keeps Block work alone when not.
func TestIssueBlockWorkRefusesAnIssueThatLatticeSelects(t *testing.T) {
	spec := rootSpec(t)
	for _, tc := range []struct {
		name    string
		repo    ghrepo.Repository
		refused bool
	}{
		{name: "the issue's repository", repo: spec.Repository, refused: true},
		{name: "another repository", repo: ghrepo.MustParse("example/other")},
	} {
		vm := testMicroVM()
		vm.BlockWork = &BlockWork{Image: testWorkDiskImage, Issues: []string{spec.Issue}}
		r := sandboxRuntime(t, SandboxConfig{Type: SandboxMicroVM, MicroVM: vm, Lattice: latticeFor(tc.repo)})
		got, err := r.prepare(spec)
		switch {
		case tc.refused && (err == nil || !strings.Contains(err.Error(), "Lattice workspace")):
			t.Errorf("%s: issue %s selected for Block work and a Lattice workspace = %v; want it refused", tc.name, spec.Issue, err)
		case !tc.refused && (err != nil || got.lattice != nil || got.blockWork() == nil):
			t.Errorf("%s: issue %s = Lattice %v, Block work %v, %v; want Block work only", tc.name, spec.Issue, got.lattice, got.blockWork(), err)
		}
	}
}

func TestProbeImageChecksTheBlockWorkWorkerImageAgainstTheDaemonContract(t *testing.T) {
	t.Parallel()
	const blockHex = "3d10089a0000000000000000000000000000000000000000000000000000beef"
	blockName := probeName(testProject, blockHex, "")
	withBlockWork := func(worker string) rigOption {
		return withOptions(func(o *Options) {
			vm := testMicroVM()
			vm.BlockWork = &BlockWork{Image: testWorkDiskImage, WorkerImage: worker}
			o.Sandbox = SandboxConfig{Type: SandboxMicroVM, MicroVM: vm}
		})
	}
	created := func(t *testing.T, g *probeRig) map[string]corev1.Container {
		t.Helper()
		containers := map[string]corev1.Container{}
		for _, write := range g.writes() {
			if write.verb != "create" || write.resource != "sandboxes" {
				continue
			}
			var s probeSandbox
			if err := k8sruntime.DefaultUnstructuredConverter.FromUnstructured(write.object.(*unstructured.Unstructured).Object, &s); err != nil {
				t.Fatal(err)
			}
			containers[s.Name] = s.Spec.PodTemplate.Spec.Containers[0]
		}
		return containers
	}
	plain := func(g *probeRig, c corev1.Container) bool {
		return len(c.Command) > 0 && c.Command[0] == g.r.tools.Legion
	}
	launched := func(g *probeRig, c corev1.Container) bool {
		want := []string{"/bin/sh", "-ec", kubeletEscape(blockWorkProbeScript), blockWorkProbeName, workDiskSeedTool, workDiskLauncher, g.r.tools.Legion, "probe-image"}
		return len(c.Command) >= len(want) && slices.Equal(c.Command[:len(want)], want)
	}

	t.Run("a worker image of its own", func(t *testing.T) {
		g := newProbeRig(t, nil, withBlockWork(testWorkDiskWorkerImage))
		g.succeeds(okLine(3) + "\n")
		if err := g.probe(probeOptions(t)); err != nil {
			t.Fatalf("ProbeImage = %v, want a pass", err)
		}
		containers := created(t, g)
		if c, ok := containers[probeSandboxName]; !ok || c.Image != testImage || !plain(g, c) {
			t.Errorf("the project image's probe = %+v (created: %t), want %s running %s directly", c, ok, testImage, g.r.tools.Legion)
		}
		if c, ok := containers[blockName]; !ok || c.Image != testWorkDiskWorkerImage || !launched(g, c) {
			t.Errorf("Block work's worker image probe = %+v (created: %t), want %s running the probe through %s", c, ok, testWorkDiskWorkerImage, workDiskLauncher)
		}
	})

	t.Run("the project image", func(t *testing.T) {
		g := newProbeRig(t, nil, withBlockWork(""))
		g.succeeds(okLine(3) + "\n")
		if err := g.probe(probeOptions(t)); err != nil {
			t.Fatalf("ProbeImage = %v, want a pass", err)
		}
		containers := created(t, g)
		if c, ok := containers[probeSandboxName]; len(containers) != 1 || !ok || c.Image != testImage || !launched(g, c) {
			t.Errorf("created probes %+v, want one of %s that runs the probe through %s", containers, testImage, workDiskLauncher)
		}
	})

	t.Run("an older legion", func(t *testing.T) {
		g := newProbeRig(t, nil, withBlockWork(testWorkDiskWorkerImage))
		g.succeeds(okLine(3) + "\n")
		g.with(func() {
			g.held = func(name string) bool {
				if name == blockName {
					g.log = okLine(2) + "\n"
				}
				return false
			}
		})
		wantContains(t, g.probe(probeOptions(t)), "runtime.kubernetes.sandbox.microvm.block_work.worker_image",
			"sha256:"+blockHex, "confirmed daemon API contract 2, this daemon requires 3")
	})

	t.Run("no Block work", func(t *testing.T) {
		g := newProbeRig(t, nil)
		g.succeeds(okLine(3) + "\n")
		if err := g.probe(probeOptions(t)); err != nil {
			t.Fatalf("ProbeImage = %v, want a pass", err)
		}
		containers := created(t, g)
		if c, ok := containers[probeSandboxName]; len(containers) != 1 || !ok || !plain(g, c) {
			t.Errorf("created probes %+v, want only the project image's, running %s directly", containers, g.r.tools.Legion)
		}
	})
}

func TestProbeInputDigestCoversTheBlockWorkWorkerImage(t *testing.T) {
	t.Parallel()
	const otherWorker = "registry.example.com/legion/worker@sha256:4d10089a0000000000000000000000000000000000000000000000000000beef"
	seen := map[string]string{}
	for _, tc := range []struct {
		name string
		work *BlockWork
	}{
		{"no Block work", nil},
		{"the project image", &BlockWork{Image: testWorkDiskImage}},
		{"a worker image of its own", &BlockWork{Image: testWorkDiskImage, WorkerImage: testWorkDiskWorkerImage}},
		{"another worker image", &BlockWork{Image: testWorkDiskImage, WorkerImage: otherWorker}},
	} {
		vm := testMicroVM()
		vm.BlockWork = tc.work
		r := sandboxRuntime(t, SandboxConfig{Type: SandboxMicroVM, MicroVM: vm})
		digest, err := r.ProbeInputDigest(probeOptions(t))
		if err != nil {
			t.Fatalf("%s: ProbeInputDigest = %v", tc.name, err)
		}
		if other, ok := seen[digest]; ok {
			t.Errorf("%s and %s share the boot probe's input digest, so one's preflight verdict would pass the other", other, tc.name)
		}
		seen[digest] = tc.name
	}
}

func TestBlockWorkProbeScriptChecksBothToolsBeforeTheProbe(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	seed, launcher := filepath.Join(dir, "legion-seed-lean"), filepath.Join(dir, "legion-workdisk-launcher")
	run := func() (string, error) {
		out, err := exec.Command("/bin/sh", "-ec", blockWorkProbeScript, blockWorkProbeName, seed, launcher, "/bin/echo", "probed").CombinedOutput()
		return string(out), err
	}
	for _, missing := range []string{seed, launcher} {
		for _, tool := range []string{seed, launcher} {
			_ = os.Remove(tool)
			if tool != missing {
				if err := os.WriteFile(tool, []byte("#!/bin/sh\nexec \"$@\"\n"), 0o755); err != nil {
					t.Fatal(err)
				}
			}
		}
		out, err := run()
		if err == nil || !strings.Contains(out, "has no executable "+missing) || strings.Contains(out, "probed") {
			t.Errorf("with %s missing, the script = %q, %v; want it refused naming it before the probe", missing, out, err)
		}
	}
	if err := os.WriteFile(launcher, []byte("#!/bin/sh\nexec \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if out, err := run(); err != nil || out != "probed\n" {
		t.Errorf("with both tools, the script = %q, %v; want the probe run through the launcher", out, err)
	}
}
