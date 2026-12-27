package sandbox

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func driftOf(t *testing.T, g *rig, r *Runtime, loc runtime.Locator) []string {
	t.Helper()
	drifted := driftReasonsOf(t, g, r, loc)
	if drifted == nil {
		return nil
	}
	return drifted.Texts()
}

func driftReasonsOf(t *testing.T, g *rig, r *Runtime, loc runtime.Locator) runtime.DriftReasons {
	t.Helper()
	name := loc.Sandbox.Name
	var differs []string
	synced := func() bool {
		held, heldPod := g.sandbox(name), g.pod(name)
		stored, err := r.storedSandbox(name)
		if err != nil {
			t.Fatalf("PodDrift %s: the store's Sandbox %s: %v", loc.Claim, name, err)
		}
		differs = differs[:0]
		if !equality.Semantic.DeepEqual(held, stored) {
			differs = append(differs, "the Sandbox")
		}
		if !equality.Semantic.DeepEqual(heldPod, r.storedPod(name)) {
			differs = append(differs, "the pod")
		}
		return len(differs) == 0
	}
	if !testwait.Holds(testwait.Bounded(t, time.Minute, time.Second), testwait.Poll, synced) {
		t.Fatalf("PodDrift %s: the stores did not hold the trackers' objects named %s: %s of the store and of the tracker differ",
			loc.Claim, name, strings.Join(differs, " and "))
	}
	drifted, err := r.PodDrift(g.ctx, runtime.Known{Claim: loc.Claim, Locator: &loc})
	if err != nil {
		t.Fatalf("PodDrift %s: %v", loc.Claim, err)
	}
	return drifted
}

var (
	operatorVolume = corev1.Volume{Name: "operator-extra", VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{
		LocalObjectReference: corev1.LocalObjectReference{Name: "legion-operator-extra"},
	}}}
	operatorMount = corev1.VolumeMount{Name: operatorVolume.Name, MountPath: "/etc/legion-operator-extra", ReadOnly: true}
)

func withOperatorVolume(o *Options) { o.Pod.Volumes = append(o.Pod.Volumes, operatorVolume) }

func withOperatorMount(o *Options) {
	withOperatorVolume(o)
	o.Pod.VolumeMounts = append(o.Pod.VolumeMounts, operatorMount)
}

func movedReservation(o *Options) {
	resources := reservations()
	resources.Issue.Requests[corev1.ResourceCPU] = resource.MustParse("5")
	resources.Issue.Limits[corev1.ResourceCPU] = resource.MustParse("5")
	o.Resources = resources
}

func shapedOptions(o *Options) {
	o.Resources = PodResources{
		Issue: corev1.ResourceRequirements{
			Requests: corev1.ResourceList{
				corev1.ResourceCPU: resource.MustParse("4"), corev1.ResourceMemory: resource.MustParse("12Gi"),
				corev1.ResourceEphemeralStorage: resource.MustParse("6Gi"),
			},
			Limits: corev1.ResourceList{
				corev1.ResourceCPU: resource.MustParse("4"), corev1.ResourceMemory: resource.MustParse("12Gi"),
				corev1.ResourceEphemeralStorage: resource.MustParse("80Gi"),
			},
		},
		Controller: reservations().Controller,
	}
	o.IssueVolume = resource.MustParse("200Gi")
	o.Pod = Pod{Volumes: []corev1.Volume{operatorVolume}, VolumeMounts: []corev1.VolumeMount{operatorMount}}
}

const (
	shapedGVisorShape = `{"image":"` + testImage + `",` +
		`"resources":{"limits":{"cpu":"4","ephemeral-storage":"80Gi","memory":"12Gi"},"requests":{"cpu":"4","ephemeral-storage":"6Gi","memory":"12Gi"}},` +
		`"volumes":[{"name":"operator-extra","configMap":{"name":"legion-operator-extra"}}],` +
		`"mounts":[{"name":"operator-extra","readOnly":true,"mountPath":"/etc/legion-operator-extra"}],` +
		`"disk":"200Gi"}`
	shapedMicroVMShape = `{"image":"` + testImage + `",` +
		`"resources":{"limits":{"cpu":"4","ephemeral-storage":"80Gi","memory":"12Gi"},"requests":{"cpu":"4","ephemeral-storage":"6Gi","memory":"12Gi"}},` +
		`"volumes":[{"name":"operator-extra","configMap":{"name":"legion-operator-extra"}}],` +
		`"mounts":[{"name":"operator-extra","readOnly":true,"mountPath":"/etc/legion-operator-extra"}],` +
		`"disk":"200Gi",` +
		`"sandbox":{"runtime_class":"microvm","default_memory":256,"compute_class":"example-microvm","storage_class":"example-microvm-rwo",` +
		`"metadata":{"workload_pool":"example-project.svc.id.goog",` +
		`"identity_provider":"https://container.googleapis.com/v1/projects/example-project/locations/us-central1/clusters/example-cluster"}}}`
	shapedMicroVMShapeWithoutMetadata = `{"image":"` + testImage + `",` +
		`"resources":{"limits":{"cpu":"4","ephemeral-storage":"80Gi","memory":"12Gi"},"requests":{"cpu":"4","ephemeral-storage":"6Gi","memory":"12Gi"}},` +
		`"volumes":[{"name":"operator-extra","configMap":{"name":"legion-operator-extra"}}],` +
		`"mounts":[{"name":"operator-extra","readOnly":true,"mountPath":"/etc/legion-operator-extra"}],` +
		`"disk":"200Gi",` +
		`"sandbox":{"runtime_class":"microvm","default_memory":256,"compute_class":"example-microvm","storage_class":"example-microvm-rwo"}}`
	shapedKeptMicroVMShape = `{"image":"` + testImage + `",` +
		`"resources":{"limits":{"cpu":"4","ephemeral-storage":"80Gi","memory":"12Gi"},"requests":{"cpu":"4","ephemeral-storage":"6Gi","memory":"12Gi"}},` +
		`"volumes":[{"name":"operator-extra","configMap":{"name":"legion-operator-extra"}}],` +
		`"mounts":[{"name":"operator-extra","readOnly":true,"mountPath":"/etc/legion-operator-extra"}],` +
		`"disk":"200Gi",` +
		`"sandbox":{"runtime_class":"microvm","default_memory":256,"compute_class":"example-microvm","storage_class":"example-microvm-rwo","keep_volume":true,` +
		`"metadata":{"workload_pool":"example-project.svc.id.goog",` +
		`"identity_provider":"https://container.googleapis.com/v1/projects/example-project/locations/us-central1/clusters/example-cluster"}}}`
	shapedControllerMicroVMShape = `{"image":"` + testImage + `",` +
		`"resources":{"limits":{"cpu":"1","ephemeral-storage":"10Gi","memory":"4Gi"},"requests":{"cpu":"1","ephemeral-storage":"1Gi","memory":"4Gi"}},` +
		`"volumes":[{"name":"operator-extra","configMap":{"name":"legion-operator-extra"}}],` +
		`"mounts":[{"name":"operator-extra","readOnly":true,"mountPath":"/etc/legion-operator-extra"}],` +
		`"disk":"200Gi",` +
		`"sandbox":{"runtime_class":"microvm","default_memory":256,"compute_class":"example-microvm",` +
		`"metadata":{"workload_pool":"example-project.svc.id.goog",` +
		`"identity_provider":"https://container.googleapis.com/v1/projects/example-project/locations/us-central1/clusters/example-cluster"}}}`
)

const testMicroVMSandboxShape = `{"runtime_class":"microvm","default_memory":256,"compute_class":"example-microvm","storage_class":"example-microvm-rwo",` +
	`"metadata":{"workload_pool":"example-project.svc.id.goog",` +
	`"identity_provider":"https://container.googleapis.com/v1/projects/example-project/locations/us-central1/clusters/example-cluster"}}`

var (
	issueInGVisor       = podShapeKey{kind: issuePod{}, sandbox: SandboxGVisor}
	issueInMicroVM      = podShapeKey{kind: issuePod{}, sandbox: SandboxMicroVM}
	controllerInGVisor  = podShapeKey{kind: controllerPod{}, sandbox: SandboxGVisor}
	controllerInMicroVM = podShapeKey{kind: controllerPod{}, sandbox: SandboxMicroVM}
)

func sandboxBlock(kind SandboxType, canaries ...string) func(*Options) {
	return func(o *Options) {
		o.Sandbox = SandboxConfig{Type: kind, CanaryIssues: canaries, MicroVM: testMicroVM()}
	}
}

func TestPodShapeRecordsTheConfigurationAPodIsBuiltFrom(t *testing.T) {
	t.Parallel()
	withoutMetadata := testMicroVM()
	withoutMetadata.Metadata = nil
	roomy := testMicroVM()
	roomy.RuntimeClass, roomy.DefaultMemory = "legion-microvm-roomy", 512
	roomyShape := func(shape string) string {
		return strings.Replace(shape, `"runtime_class":"microvm","default_memory":256,`, `"runtime_class":"legion-microvm-roomy","default_memory":512,`, 1)
	}
	for name, tc := range map[string]struct {
		block SandboxConfig
		key   podShapeKey
		want  string
	}{
		"a gVisor issue pod": {SandboxConfig{}, issueInGVisor, shapedGVisorShape},
		"a gVisor issue pod beside a microvm block": {
			SandboxConfig{CanaryIssues: []string{"LEGION-209"}, MicroVM: testMicroVM()}, issueInGVisor, shapedGVisorShape,
		},
		"a microVM issue pod": {
			SandboxConfig{CanaryIssues: []string{"LEGION-209"}, MicroVM: testMicroVM()}, issueInMicroVM, shapedMicroVMShape,
		},
		"a microVM issue pod whose block names no metadata endpoint": {
			SandboxConfig{Type: SandboxMicroVM, MicroVM: withoutMetadata}, issueInMicroVM, shapedMicroVMShapeWithoutMetadata,
		},
		"a microVM issue pod whose block keeps its volume": {
			SandboxConfig{Type: SandboxMicroVM, MicroVM: keptMicroVM()}, issueInMicroVM, shapedKeptMicroVMShape,
		},
		"a gVisor issue pod beside a microvm block that keeps its volume": {
			SandboxConfig{CanaryIssues: []string{"LEGION-209"}, MicroVM: keptMicroVM()}, issueInGVisor, shapedGVisorShape,
		},
		"a microVM issue pod whose block names its runtime class and guest memory": {
			SandboxConfig{Type: SandboxMicroVM, MicroVM: roomy}, issueInMicroVM, roomyShape(shapedMicroVMShape),
		},
		"a gVisor issue pod beside a microvm block that names its runtime class and guest memory": {
			SandboxConfig{CanaryIssues: []string{"LEGION-209"}, MicroVM: roomy}, issueInGVisor, shapedGVisorShape,
		},
		"the controller's pod in a microVM": {
			SandboxConfig{Type: SandboxMicroVM, MicroVM: testMicroVM()}, controllerInMicroVM, shapedControllerMicroVMShape,
		},
		"the controller's pod in a microVM whose block keeps an issue pod's volume": {
			SandboxConfig{Type: SandboxMicroVM, MicroVM: keptMicroVM()}, controllerInMicroVM, shapedControllerMicroVMShape,
		},
		"the controller's pod in a microVM whose block names its runtime class and guest memory": {
			SandboxConfig{Type: SandboxMicroVM, MicroVM: roomy}, controllerInMicroVM, roomyShape(shapedControllerMicroVMShape),
		},
	} {
		t.Run(name, func(t *testing.T) {
			opts := testOptions()
			shapedOptions(&opts)
			opts.Sandbox = tc.block
			r, err := configure(opts)
			if err != nil {
				t.Fatal(err)
			}
			if got := r.podShapes[tc.key]; got != tc.want {
				t.Errorf("podShape =\n%s\nwant\n%s", got, tc.want)
			}
		})
	}
}

func TestPodShapeEncodesEqualConfigurationsIdentically(t *testing.T) {
	t.Parallel()
	spelled := func(cpu, memory, storage, disk string, keys ...corev1.ResourceName) *Runtime {
		t.Helper()
		opts := testOptions()
		requests, limits := corev1.ResourceList{}, corev1.ResourceList{}
		for _, key := range keys {
			request, limit := cpu, cpu
			switch key {
			case corev1.ResourceMemory:
				request, limit = memory, memory
			case corev1.ResourceEphemeralStorage:
				request, limit = storage, storage
			}
			requests[key], limits[key] = resource.MustParse(request), resource.MustParse(limit)
		}
		opts.Resources = PodResources{
			Issue:      corev1.ResourceRequirements{Requests: requests, Limits: limits},
			Controller: reservations().Controller,
		}
		opts.IssueVolume = resource.MustParse(disk)
		opts.Pod = Pod{Volumes: []corev1.Volume{operatorVolume}, VolumeMounts: []corev1.VolumeMount{operatorMount}}
		r, err := configure(opts)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	keys := []corev1.ResourceName{corev1.ResourceCPU, corev1.ResourceMemory, corev1.ResourceEphemeralStorage}
	first := spelled("2", "8Gi", "6Gi", "200Gi", keys...)
	again := spelled("2", "8Gi", "6Gi", "200Gi", keys[2], keys[1], keys[0])
	if podShape(first, issuePod{}, nil, false) != podShape(again, issuePod{}, nil, false) {
		t.Fatalf("two spellings of one configuration encode differently:\n%s\n%s", podShape(first, issuePod{}, nil, false), podShape(again, issuePod{}, nil, false))
	}
	if got, repeated := podShape(first, issuePod{}, nil, false), podShape(first, issuePod{}, nil, false); got != repeated {
		t.Fatalf("one configuration encodes differently twice:\n%s\n%s", got, repeated)
	}

	otherwise := spelled("2", "8192Mi", "6144Mi", "204800Mi", keys...)
	if podShape(first, issuePod{}, nil, false) != podShape(otherwise, issuePod{}, nil, false) {
		t.Fatalf("the same amounts spelled otherwise encode differently:\n%s\n%s", podShape(first, issuePod{}, nil, false), podShape(otherwise, issuePod{}, nil, false))
	}
	built := &sandbox{Spec: sandboxSpec{PodTemplate: podTemplate{
		Metadata: podMetadata{Annotations: map[string]string{podShapeAnnotation: podShape(first, issuePod{}, nil, false)}},
	}}}
	if drifted := podShapeDrift(built, podShape(otherwise, issuePod{}, nil, false)); len(drifted) > 0 {
		t.Errorf("podShapeDrift = %q, want nothing: the same amounts spelled otherwise are the same configuration", drifted)
	}

	withRoles := &sandbox{Spec: sandboxSpec{PodTemplate: podTemplate{Metadata: podMetadata{Annotations: map[string]string{
		podShapeAnnotation: strings.TrimSuffix(podShape(first, issuePod{}, nil, false), "}") + `,"roles":["checker"]}`,
	}}}}}
	if drifted := podShapeDrift(withRoles, podShape(first, issuePod{}, nil, false)); len(drifted) > 0 {
		t.Errorf("podShapeDrift of a shape that records roles = %+v, want no reason", drifted)
	}
	if podImageDrift(withRoles, podShape(first, issuePod{}, nil, false)) {
		t.Error("podImageDrift of a shape that records roles = true, want false: its image is the configured one")
	}
}

func TestPodShapeIgnoresTheCacheTrimmersSettings(t *testing.T) {
	t.Parallel()
	shaped := func(trim *shimwire.LauncherVolumeTrim) *Runtime {
		t.Helper()
		opts := testOptions()
		opts.Pod = Pod{Volumes: []corev1.Volume{operatorVolume}, VolumeMounts: []corev1.VolumeMount{operatorMount}}
		opts.VolumeTrim = trim
		r, err := configure(opts)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	none := shaped(nil)
	trimming := shaped(&shimwire.LauncherVolumeTrim{HighPercent: 85, LowPercent: 70, MinAgeMinutes: 120, IntervalSeconds: 60})
	for _, shape := range []struct {
		kind    podKind
		microVM *MicroVM
	}{{issuePod{}, nil}, {controllerPod{}, nil}, {issuePod{}, testMicroVM()}, {controllerPod{}, testMicroVM()}} {
		if podShape(none, shape.kind, shape.microVM, false) != podShape(trimming, shape.kind, shape.microVM, false) {
			t.Fatalf("%T (microvm %v) encodes differently once the trimmer is configured:\n%s\n%s", shape.kind, shape.microVM != nil,
				podShape(none, shape.kind, shape.microVM, false), podShape(trimming, shape.kind, shape.microVM, false))
		}
	}
	built := &sandbox{Spec: sandboxSpec{PodTemplate: podTemplate{
		Metadata: podMetadata{Annotations: map[string]string{podShapeAnnotation: podShape(none, issuePod{}, nil, false)}},
	}}}
	if drifted := podShapeDrift(built, podShape(trimming, issuePod{}, nil, false)); len(drifted) > 0 {
		t.Errorf("podShapeDrift = %q, want nothing: the trimmer's settings are no part of a pod's shape", drifted)
	}
}

func TestPodDriftIsNothingForAPodALaunchJustCreated(t *testing.T) {
	t.Parallel()
	for name, options := range map[string][]rigOption{
		"a bare deployment":                 nil,
		"with the operator's volume":        {withOptions(withOperatorVolume)},
		"with the operator's volume mounts": {withOptions(withOperatorMount)},
	} {
		t.Run(name, func(t *testing.T) {
			g := newRig(t, nil, options...)
			for _, spec := range []runtime.SpawnSpec{workerSpec(t), controllerSpec(t)} {
				loc := g.spawn(spec)
				if drifted := driftOf(t, g, g.r, loc); len(drifted) > 0 {
					t.Errorf("%s: PodDrift = %q, want nothing of a pod its own launch just created", spec.Claim, drifted)
				}
			}
		})
	}
}

func TestPodDriftNamesEachConfigurationKeyThatMoved(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		before, now func(*Options)
		key         string
	}{
		"the same configuration":   {func(*Options) {}, func(*Options) {}, ""},
		"another image":            {func(*Options) {}, func(o *Options) { o.Image = nextImage }, "image"},
		"another reservation":      {func(*Options) {}, movedReservation, "resources"},
		"an operator volume added": {func(*Options) {}, withOperatorVolume, "volumes"},
		"an operator mount added":  {withOperatorVolume, withOperatorMount, "mounts"},
		"another disk size":        {func(*Options) {}, func(o *Options) { o.IssueVolume = resource.MustParse("40Gi") }, "disk"},
	} {
		t.Run(name, func(t *testing.T) {
			g := newRig(t, nil, withOptions(tc.before))
			loc := g.spawn(workerSpec(t))
			r2 := secondRuntime(t, g, tc.now)()
			drifted := driftOf(t, g, r2, loc)
			switch {
			case tc.key == "" && len(drifted) > 0:
				t.Fatalf("PodDrift = %q, want nothing: the configuration did not move", drifted)
			case tc.key == "":
			case len(drifted) != 1 || !strings.HasPrefix(drifted[0], tc.key+" "):
				t.Fatalf("PodDrift = %q, want exactly one reason naming %s", drifted, tc.key)
			case !strings.Contains(drifted[0], ", now "):
				t.Fatalf("PodDrift = %q, want it to name what the pod holds and what it would be handed now", drifted)
			}
		})
	}
}

func TestPodDriftComparesASandboxWithoutAPodShapeByImageAlone(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		before, now func(*Options)
		drifted     bool
	}{
		"the same configuration":   {func(*Options) {}, func(*Options) {}, false},
		"another reservation":      {func(*Options) {}, movedReservation, false},
		"an operator volume added": {func(*Options) {}, withOperatorVolume, false},
		"an operator mount added":  {withOperatorVolume, withOperatorMount, false},
		"another disk size":        {func(*Options) {}, func(o *Options) { o.IssueVolume = resource.MustParse("40Gi") }, false},
		"another image":            {func(*Options) {}, func(o *Options) { o.Image = nextImage }, true},
	} {
		t.Run(name, func(t *testing.T) {
			g := newRig(t, nil, withOptions(tc.before))
			loc := g.spawn(workerSpec(t))
			r2 := secondRuntime(t, g, tc.now)()
			forgetPodShape(t, g, r2, loc.Sandbox.Name)
			drifted := driftOf(t, g, r2, loc)
			if (len(drifted) > 0) != tc.drifted {
				t.Fatalf("PodDrift = %q, want drifted %t of a sandbox that records no shape", drifted, tc.drifted)
			}
			if tc.drifted && !strings.HasPrefix(drifted[0], "image ") {
				t.Fatalf("PodDrift = %q, want its one reason to name the image", drifted)
			}
		})
	}
}

func forgetPodShape(t *testing.T, g *rig, r *Runtime, name string) {
	t.Helper()
	holdPodShape(t, g, r, name, "")
}

func holdPodShape(t *testing.T, g *rig, r *Runtime, name, shape string) {
	t.Helper()
	s := g.sandbox(name)
	if s == nil {
		t.Fatalf("sandbox %s is absent", name)
	}
	annotations := map[string]string{}
	for key, value := range s.Spec.PodTemplate.Metadata.Annotations {
		if key != podShapeAnnotation {
			annotations[key] = value
		}
	}
	if shape != "" {
		annotations[podShapeAnnotation] = shape
	}
	s.Spec.PodTemplate.Metadata.Annotations = annotations
	u, err := encodeSandbox(*s)
	if err != nil {
		t.Fatal(err)
	}
	if err := g.dyn.Tracker().Update(sandboxGVR, u, testNamespace); err != nil {
		t.Fatal(err)
	}
	g.eventually("the sandbox store to see "+name+" recording the shape "+shape, func() bool {
		stored, err := r.storedSandbox(name)
		return err == nil && stored != nil && stored.Spec.PodTemplate.Metadata.Annotations[podShapeAnnotation] == shape
	})
}

func TestAGVisorPodRecordedBeforeThisReleaseReadsNoDrift(t *testing.T) {
	t.Parallel()
	for name, block := range map[string]func(*Options){
		"the gVisor default":                   func(*Options) {},
		"gvisor beside an inert microvm block": sandboxBlock(SandboxGVisor),
	} {
		t.Run(name, func(t *testing.T) {
			g := newRig(t, nil, withOptions(shapedOptions))
			loc := g.spawn(workerSpec(t))
			r2 := secondRuntime(t, g, func(o *Options) {
				shapedOptions(o)
				block(o)
			})()
			holdPodShape(t, g, r2, loc.Sandbox.Name, shapedGVisorShape)
			if got := r2.podShapes[issueInGVisor]; got != shapedGVisorShape {
				t.Errorf("a gVisor issue pod is built now from\n%s\nwant the shape every release before the sandbox setting recorded\n%s", got, shapedGVisorShape)
			}
			if drifted := driftOf(t, g, r2, loc); len(drifted) > 0 {
				t.Errorf("PodDrift = %q of a gVisor pod a release before the sandbox setting built, want nothing", drifted)
			}
		})
	}
}

func TestPuttingAnIssueOnTheCanaryListDriftsThatIssuesPodAlone(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	canary, other := g.spawn(workerSpec(t)), g.spawn(childSpec(t))
	r2 := secondRuntime(t, g, sandboxBlock(SandboxGVisor, testTree))()
	if drifted, want := driftOf(t, g, r2, canary), "sandbox null, now "+testMicroVMSandboxShape; !slices.Equal(drifted, []string{want}) {
		t.Errorf("PodDrift of the canary %s's pod = %q, want %q and nothing beside it", testTree, drifted, want)
	}
	if drifted := driftOf(t, g, r2, other); len(drifted) > 0 {
		t.Errorf("PodDrift of LEGION-209's pod = %q, want nothing: no canary list names its issue", drifted)
	}
}

func TestSettingTheProjectToMicroVMDriftsEveryGVisorIssuePod(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	locs := []runtime.Locator{g.spawn(workerSpec(t)), g.spawn(childSpec(t))}
	r2 := secondRuntime(t, g, sandboxBlock(SandboxMicroVM))()
	want := "sandbox null, now " + testMicroVMSandboxShape
	for _, loc := range locs {
		if drifted := driftOf(t, g, r2, loc); !slices.Equal(drifted, []string{want}) {
			t.Errorf("PodDrift of %s's pod = %q, want %q and nothing beside it", loc.Claim, drifted, want)
		}
	}
}

func TestTheSwitchLeavesCanaryMicroVMPodsUndrifted(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withOptions(sandboxBlock(SandboxGVisor, testTree)))
	canary, other := g.spawn(workerSpec(t)), g.spawn(childSpec(t))
	if held, built := g.sandbox(canary.Sandbox.Name).Spec.PodTemplate.Metadata.Annotations[podShapeAnnotation], g.r.podShapes[issueInMicroVM]; held != built {
		t.Fatalf("the canary's pod records the shape %s, want the microVM one %s, or this case proves nothing", held, built)
	}
	r2 := secondRuntime(t, g, sandboxBlock(SandboxMicroVM))()
	if drifted := driftOf(t, g, r2, canary); len(drifted) > 0 {
		t.Errorf("PodDrift of the canary %s's microVM pod = %q, want nothing: its issue runs in a microVM still", testTree, drifted)
	}
	if drifted, want := driftOf(t, g, r2, other), "sandbox null, now "+testMicroVMSandboxShape; !slices.Equal(drifted, []string{want}) {
		t.Errorf("PodDrift of LEGION-209's gVisor pod = %q, want %q and nothing beside it", drifted, want)
	}
}

func TestACanaryIssueOfAMicroVMProjectDriftsToGVisor(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withOptions(sandboxBlock(SandboxMicroVM)))
	canary, other := g.spawn(workerSpec(t)), g.spawn(childSpec(t))
	r2 := secondRuntime(t, g, sandboxBlock(SandboxMicroVM, testTree))()
	if drifted, want := driftOf(t, g, r2, canary), "sandbox "+testMicroVMSandboxShape+", now null"; !slices.Equal(drifted, []string{want}) {
		t.Errorf("PodDrift of the canary %s's pod = %q, want %q and nothing beside it", testTree, drifted, want)
	}
	if drifted := driftOf(t, g, r2, other); len(drifted) > 0 {
		t.Errorf("PodDrift of LEGION-209's microVM pod = %q, want nothing: its issue runs in a microVM still", drifted)
	}
}

func TestAMicroVMStorageClassChangeDriftsMicroVMPodsAlone(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		move func(*MicroVM)
		now  string
	}{
		"its storage class": {
			func(m *MicroVM) { m.StorageClass = "example-microvm-ssd" },
			strings.Replace(testMicroVMSandboxShape, `"storage_class":"example-microvm-rwo"`, `"storage_class":"example-microvm-ssd"`, 1),
		},
		"its metadata endpoint": {
			func(m *MicroVM) { m.Metadata = nil },
			`{"runtime_class":"microvm","default_memory":256,"compute_class":"example-microvm","storage_class":"example-microvm-rwo"}`,
		},
		"its runtime class": {
			func(m *MicroVM) { m.RuntimeClass = "legion-microvm-roomy" },
			strings.Replace(testMicroVMSandboxShape, `"runtime_class":"microvm"`, `"runtime_class":"legion-microvm-roomy"`, 1),
		},
		"its guest memory": {
			func(m *MicroVM) { m.DefaultMemory = 512 },
			strings.Replace(testMicroVMSandboxShape, `"default_memory":256`, `"default_memory":512`, 1),
		},
	} {
		t.Run(name, func(t *testing.T) {
			g := newRig(t, nil, withOptions(sandboxBlock(SandboxGVisor, testTree)))
			microVM, gVisor := g.spawn(workerSpec(t)), g.spawn(childSpec(t))
			r2 := secondRuntime(t, g, func(o *Options) {
				sandboxBlock(SandboxGVisor, testTree)(o)
				tc.move(o.Sandbox.MicroVM)
			})()
			if drifted, want := driftOf(t, g, r2, microVM), "sandbox "+testMicroVMSandboxShape+", now "+tc.now; !slices.Equal(drifted, []string{want}) {
				t.Errorf("PodDrift of the microVM pod = %q, want %q and nothing beside it", drifted, want)
			}
			if drifted := driftOf(t, g, r2, gVisor); len(drifted) > 0 {
				t.Errorf("PodDrift of LEGION-209's gVisor pod = %q, want nothing: it is built from nothing of the microvm block", drifted)
			}
		})
	}
}

func TestAKeepVolumeChangeDriftsMicroVMPodsAlone(t *testing.T) {
	t.Parallel()
	kept := strings.Replace(testMicroVMSandboxShape, `"storage_class":"example-microvm-rwo"`, `"storage_class":"example-microvm-rwo","keep_volume":true`, 1)
	keeping := func(on bool) func(*Options) {
		return func(o *Options) {
			sandboxBlock(SandboxGVisor, testTree)(o)
			o.Sandbox.MicroVM.KeepVolume = on
		}
	}
	for name, tc := range map[string]struct {
		before, now bool
		held, want  string
	}{
		"turned on":  {false, true, testMicroVMSandboxShape, kept},
		"turned off": {true, false, kept, testMicroVMSandboxShape},
	} {
		t.Run(name, func(t *testing.T) {
			g := newRig(t, nil, withOptions(keeping(tc.before)))
			microVM, gVisor := g.spawn(workerSpec(t)), g.spawn(childSpec(t))
			r2 := secondRuntime(t, g, keeping(tc.now))()
			if drifted, want := driftOf(t, g, r2, microVM), "sandbox "+tc.held+", now "+tc.want; !slices.Equal(drifted, []string{want}) {
				t.Errorf("PodDrift of the microVM pod = %q, want %q and nothing beside it", drifted, want)
			}
			if drifted := driftOf(t, g, r2, gVisor); len(drifted) > 0 {
				t.Errorf("PodDrift of LEGION-209's gVisor pod = %q, want nothing: keep_volume keeps no gVisor pod's volume", drifted)
			}
		})
	}
	t.Run("off writes no keep_volume key", func(t *testing.T) {
		opts := testOptions()
		shapedOptions(&opts)
		block := testMicroVM()
		block.KeepVolume = false
		opts.Sandbox = SandboxConfig{Type: SandboxMicroVM, MicroVM: block}
		r, err := configure(opts)
		if err != nil {
			t.Fatal(err)
		}
		if got := r.podShapes[issueInMicroVM]; got != shapedMicroVMShape {
			t.Errorf("podShape with keep_volume off =\n%s\nwant\n%s", got, shapedMicroVMShape)
		}
	})
}

func TestPodDriftReadsTheFacetsThatAreNoLongerStaleAddresses(t *testing.T) {
	t.Parallel()
	const overlay = "/etc/legion-operator-extra/fallback.yml"
	for name, tc := range map[string]struct {
		now  func(*Options)
		says string
	}{
		"a role's overlays": {now: func(o *Options) {
			withOperatorMount(o)
			o.RoleConfigFiles = map[claim.Role][]string{claim.RoleTester: {overlay}}
		}, says: "role_config_files.tester " + overlay},
		"the broker's enrollment": {now: func(o *Options) {
			o.AgentSecrets = &AgentSecrets{URL: "https://secrets.internal.example", Audience: "agent-secrets", TokenExpiry: time.Hour}
		}, says: agentSecretsTokenVolume},
		"the session store": {now: func(o *Options) { o.SessionStore = cloudSQLStore }, says: "the session store"},
	} {
		t.Run(name, func(t *testing.T) {
			g := newRig(t, nil)
			loc := g.spawn(workerSpec(t))
			r2 := secondRuntime(t, g, tc.now)()
			g.connectRunning(workerToken, loc.Sandbox.Generation)
			g.eventually("the tester's launcher to report its child to the restarted daemon", func() bool {
				state, connected := r2.launchers.state(workerToken, loc.Sandbox.PodUID)
				return connected && state.Child != nil
			})
			drifted := strings.Join(driftOf(t, g, r2, loc), "; ")
			if !strings.Contains(drifted, tc.says+" ") {
				t.Errorf("PodDrift = %q, want a reason naming %s", drifted, tc.says)
			}
			obs := readopt(t, g.ctx, r2, loc)[0]
			if strings.Contains(obs.Detail, tc.says) {
				t.Errorf("%s (%s) names %s, which is its round's to act on and no repoint's", obs.Kind, obs.Detail, tc.says)
			}
			if obs.Kind != runtime.Alive {
				t.Errorf("%s (%s), want the role alive: a drifted pod is its round's to replace, never a repoint's", obs.Kind, obs.Detail)
			}
		})
	}
}

func TestPodDriftNamesTheServiceAccountThePodRunsAs(t *testing.T) {
	t.Parallel()
	const says = "account default, now legion-worker"
	for name, tc := range map[string]struct {
		account string
		stored  func(*corev1.Pod)
		says    string
	}{
		"a pod on default under a configuration naming another account": {otherAccount, nil, says},
		"a pod already on the configured account":                       {otherAccount, onAccount(otherAccount), ""},
		"no configured account and a pod on default":                    {"", onAccount(defaultServiceAccount), ""},
		"no configured account and a pod on a named one":                {"", onAccount(otherAccount), "account legion-worker, now default"},
	} {
		t.Run(name, func(t *testing.T) {
			g := newRig(t, nil)
			loc := g.spawn(workerSpec(t))
			if tc.stored != nil {
				g.update(g.pod(loc.Sandbox.Name), tc.stored)
			}
			r2 := restartedOver(t, g, loc, func(o *Options) { o.Pod.ServiceAccount = tc.account })
			drifted := driftReasonsOf(t, g, r2, loc)
			switch {
			case tc.says == "" && len(drifted) > 0:
				t.Errorf("PodDrift = %+v of a pod on the configured account, want nothing", drifted)
			case tc.says != "" && !slices.Equal(drifted, runtime.DriftReasons{{Kind: runtime.DriftAccount, Text: tc.says}}):
				t.Errorf("PodDrift = %+v, want %q of the account's kind and nothing beside it", drifted, tc.says)
			}
		})
	}
}

func TestPodDriftIsNothingForTheControllersPod(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	loc := g.spawn(controllerSpec(t))
	r2 := secondRuntime(t, g, func(o *Options) {
		o.Image = nextImage
		o.IssueVolume = resource.MustParse("40Gi")
		o.Pod.ServiceAccount = otherAccount
		withOperatorMount(o)
	})()
	if drifted := driftOf(t, g, r2, loc); len(drifted) > 0 {
		t.Errorf("PodDrift = %q of the controller's pod, want nothing", drifted)
	}
}

func TestPodRepositoryIsWhatThePodsWorkspaceFetchClones(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	worker := workerSpec(t)
	loc := g.spawn(worker)
	repositoryOf := func(k runtime.Known) string {
		t.Helper()
		repo, err := g.r.PodRepository(g.ctx, k)
		if err != nil {
			t.Fatalf("PodRepository %s: %v", k.Claim, err)
		}
		return repo
	}
	if got, want := repositoryOf(runtime.Known{Claim: loc.Claim, Locator: &loc}), worker.Repository.String(); got != want {
		t.Errorf("PodRepository = %q, want %q: the pod was built from the repository its launch named", got, want)
	}
	if got := repositoryOf(runtime.Known{Claim: workerToken}); got != "" {
		t.Errorf("PodRepository of a claim running nowhere = %q, want nothing", got)
	}
	controller := g.spawn(controllerSpec(t))
	if got := repositoryOf(runtime.Known{Claim: controller.Claim, Locator: &controller}); got != "" {
		t.Errorf("PodRepository of the controller's pod = %q, want nothing: it clones no repository", got)
	}
}

func TestPodDriftSaysThePodTheLocatorRecordsIsNotThere(t *testing.T) {
	t.Parallel()
	moved := func(o *Options) { o.Image = nextImage }

	g := newRig(t, nil)
	loc := g.spawn(workerSpec(t))
	r2 := secondRuntime(t, g, moved)()
	if drifted, err := r2.PodDrift(g.ctx, runtime.Known{Claim: workerToken}); err != nil || len(drifted) > 0 {
		t.Errorf("PodDrift of a claim running nowhere = %q, %v; want nothing", drifted, err)
	}

	name := loc.Sandbox.Name
	if err := g.kube.Tracker().Delete(podsGVR, testNamespace, name); err != nil {
		t.Fatal(err)
	}
	g.eventually("the controller to make another pod", func() bool {
		pod := r2.storedPod(name)
		return pod != nil && string(pod.UID) != loc.Sandbox.PodUID
	})
	if drifted, err := r2.PodDrift(g.ctx, runtime.Known{Claim: loc.Claim, Locator: &loc}); !errors.Is(err, runtime.ErrPodGone) || len(drifted) > 0 {
		t.Errorf("PodDrift of a locator's replaced pod = %q, %v; want runtime.ErrPodGone", drifted, err)
	}

	gone := newRig(t, nil)
	goneLoc := gone.spawn(workerSpec(t))
	r3 := secondRuntime(t, gone, moved)()
	if err := gone.dyn.Tracker().Delete(sandboxGVR, testNamespace, goneLoc.Sandbox.Name); err != nil {
		t.Fatal(err)
	}
	gone.eventually("the sandbox store to see it gone", func() bool {
		s, err := r3.storedSandbox(goneLoc.Sandbox.Name)
		return err == nil && s == nil
	})
	if drifted, err := r3.PodDrift(gone.ctx, runtime.Known{Claim: goneLoc.Claim, Locator: &goneLoc}); !errors.Is(err, runtime.ErrPodGone) || len(drifted) > 0 {
		t.Errorf("PodDrift of an absent sandbox = %q, %v; want runtime.ErrPodGone", drifted, err)
	}
}

func TestIssuePodIsThePodTheIssuesSandboxHoldsNow(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	loc := g.spawn(workerSpec(t))
	if pod, read := g.r.IssuePod(testTree); !read || pod != loc.Sandbox.PodUID {
		t.Errorf("IssuePod of %s = %q, read %t; want the pod the launch recorded, %s", testTree, pod, read, loc.Sandbox.PodUID)
	}

	name := loc.Sandbox.Name
	if err := g.kube.Tracker().Delete(podsGVR, testNamespace, name); err != nil {
		t.Fatal(err)
	}
	g.eventually("the controller to make another pod", func() bool {
		pod := g.r.storedPod(name)
		return pod != nil && string(pod.UID) != loc.Sandbox.PodUID
	})
	if pod, read := g.r.IssuePod(testTree); !read || pod == "" || pod == loc.Sandbox.PodUID {
		t.Errorf("IssuePod of %s once its pod was made again = %q, read %t; want the new pod's uid", testTree, pod, read)
	}

	if err := g.dyn.Tracker().Delete(sandboxGVR, testNamespace, name); err != nil {
		t.Fatal(err)
	}
	g.eventually("the sandbox store to see it gone", func() bool {
		s, err := g.r.storedSandbox(name)
		return err == nil && s == nil
	})
	if pod, read := g.r.IssuePod(testTree); !read || pod != "" {
		t.Errorf("IssuePod of %s with its Sandbox gone = %q, read %t; want no pod, read", testTree, pod, read)
	}
	if pod, read := g.r.IssuePod("LEGION-999"); !read || pod != "" {
		t.Errorf("IssuePod of an issue with no Sandbox = %q, read %t; want no pod, read", pod, read)
	}
}

// TestPodDriftReadsASuspendedSandboxAsAGonePodWhateverItNames holds what the test it replaces
// held, that a suspended Sandbox's pod is read as gone whatever pod its marks name, and adds the
// one case that answered no drift before: a round's mark over the pod of a suspended Sandbox.
// Nothing in this change suspends a Sandbox for a round, so that state is what the previous
// daemon leaves at an upgrade, and the round over it must end once, as over a gone pod.
func TestPodDriftReadsASuspendedSandboxAsAGonePodWhateverItNames(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	g.suspendDelay.Store(int64(time.Minute))
	loc := g.spawn(workerSpec(t))
	name := loc.Sandbox.Name
	r2 := secondRuntime(t, g, func(o *Options) { o.Image = nextImage })()
	if drifted := driftOf(t, g, r2, loc); len(drifted) == 0 {
		t.Fatal("PodDrift of the running pod is empty, so this case proves nothing: nothing below could be read as the drift that cleared")
	}

	suspended := func(what string, ok func(*sandbox) bool) {
		t.Helper()
		g.eventually("the sandbox store to see "+what, func() bool {
			s, err := r2.storedSandbox(name)
			return err == nil && s != nil && s.mode() == modeSuspended && ok(s)
		})
		if pod := g.pod(name); pod == nil || string(pod.UID) != loc.Sandbox.PodUID {
			t.Fatalf("the pod of %s went while it was %s, so this case reads a pod that is gone rather than one on its way out", name, what)
		}
	}
	gone := func(what string) {
		t.Helper()
		if drifted, err := r2.PodDrift(g.ctx, runtime.Known{Claim: loc.Claim, Locator: &loc}); !errors.Is(err, runtime.ErrPodGone) || len(drifted) > 0 {
			t.Errorf("PodDrift of %s = %q, %v; want runtime.ErrPodGone", what, drifted, err)
		}
	}

	if _, err := g.r.suspend(g.ctx, g.sandbox(name)); err != nil {
		t.Fatalf("suspend the sandbox: %v", err)
	}
	suspended("it suspended naming no replaced pod", func(s *sandbox) bool { return s.Annotations[displacedAnnotation] == "" })
	gone("a suspended sandbox naming no replaced pod")

	if _, err := g.r.suspendAnnotating(g.ctx, g.sandbox(name), displacing(types.UID(loc.Sandbox.PodUID), launchReplacement, "")); err != nil {
		t.Fatalf("name the locator's own pod as the one a launch replaced: %v", err)
	}
	suspended("a launch's replacement of the locator's own pod", func(s *sandbox) bool {
		_, forRound := s.Annotations[roundDisplacedAnnotation]
		return s.Annotations[displacedAnnotation] == loc.Sandbox.PodUID && !forRound
	})
	gone("a pod a launch's replacement suspended the sandbox over")

	if _, err := g.r.suspendAnnotating(g.ctx, g.sandbox(name), displacing("uid-pod-earlier", roundReplacement, "")); err != nil {
		t.Fatalf("name an earlier pod as the one the daemon replaced: %v", err)
	}
	suspended("it naming an earlier replaced pod", func(s *sandbox) bool {
		return s.Annotations[roundDisplacedAnnotation] == "uid-pod-earlier"
	})
	gone("a suspended sandbox naming another pod as the one its round replaced")

	if _, err := g.r.suspendAnnotating(g.ctx, g.sandbox(name), displacing(types.UID(loc.Sandbox.PodUID), roundReplacement, "")); err != nil {
		t.Fatalf("name the locator's own pod as the one this round replaced: %v", err)
	}
	suspended("it naming the locator's own pod for its round", func(s *sandbox) bool {
		return s.Annotations[roundDisplacedAnnotation] == loc.Sandbox.PodUID
	})
	gone("a suspended sandbox naming the locator's own pod for its round")
}

func TestARoundMainsDaemonSuspendedEndsOnceAtTheUpgrade(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	g.suspendDelay.Store(int64(time.Minute))
	loc := g.spawn(workerSpec(t))
	name, recorded := loc.Sandbox.Name, loc.Sandbox.PodUID
	if _, err := g.r.suspendAnnotating(g.ctx, g.sandbox(name), displacing(types.UID(recorded), roundReplacement, "")); err != nil {
		t.Fatalf("suspend the Sandbox over the pod, as the previous daemon's round did: %v", err)
	}
	g.eventually("the store to see the suspension the previous daemon's round made", func() bool {
		s, err := g.r.storedSandbox(name)
		return err == nil && s != nil && s.mode() == modeSuspended && s.Annotations[roundDisplacedAnnotation] == recorded &&
			s.Annotations[displacedAnnotation] == recorded
	})
	if pod := g.pod(name); pod == nil || string(pod.UID) != recorded {
		t.Fatalf("the pod of %s went before the reading, so this case does not read the state the upgrade finds", name)
	}
	r2 := secondRuntime(t, g, func(*Options) {})()
	g.eventually("the restarted runtime's store to hold the suspended Sandbox", func() bool {
		s, err := r2.storedSandbox(name)
		return err == nil && s != nil && s.mode() == modeSuspended
	})
	if drifted, err := r2.PodDrift(g.ctx, runtime.Known{Claim: loc.Claim, Locator: &loc}); !errors.Is(err, runtime.ErrPodGone) || len(drifted) > 0 {
		t.Errorf("PodDrift of the pod the previous daemon's round suspended = %q, %v; want it gone, so the sweep ends that round once over a gone pod", drifted, err)
	}
	if drifted, err := r2.IssuePodDrift(g.ctx, testTree, recorded, []claim.Role{claim.RoleTester}); !errors.Is(err, runtime.ErrPodGone) || len(drifted) > 0 {
		t.Errorf("IssuePodDrift of that pod = %q, %v; want it gone, so the round open at the boot ends as that replacement", drifted, err)
	}
	if state := actStateOf(t, g, r2, testTree, recorded); state != runtime.ActMade {
		t.Errorf("ReadAct over that pod = %v, want the act made: the previous daemon's suspension made it", state)
	}
}

// TestPodDriftReadsAPodEveryDecisionNamesAsDecided holds what the test it replaces held, that a
// pod the daemon has decided to replace opens no new round, whether an update round or a launch
// decided it. The two no longer read differently: a launch's mark no longer comes with a
// suspension, so the pod stands under either mark, and a reader that answered gone would end the
// round over a pod whose roles still run.
func TestPodDriftReadsAPodEveryDecisionNamesAsDecided(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		moved   func(*Options)
		replace func(*rig, *Runtime, runtime.Locator, runtime.SpawnSpec) error
	}{
		"the round's own replacement in flight": {
			moved: withOperatorVolume,
			replace: func(g *rig, r *Runtime, loc runtime.Locator, _ runtime.SpawnSpec) error {
				_, err := r.ReplacePod(g.ctx, runtime.Known{Claim: loc.Claim, Locator: &loc}, stillDue)
				return err
			},
		},
		"a launch replacing the same pod": {
			moved: func(o *Options) { withOperatorVolume(o); moveStream(o) },
			replace: func(g *rig, r *Runtime, loc runtime.Locator, spec runtime.SpawnSpec) error {
				spec.Generation, spec.BootToken, spec.ResumeSessionFile = 2, "boot-g2", resumeSession
				_, err := r.Resume(g.ctx, &loc, spec)
				return err
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			g := newRig(t, nil)
			spec := workerSpec(t)
			loc := g.spawn(spec)
			sandboxName := loc.Sandbox.Name
			r2 := secondRuntime(t, g, tc.moved)()
			g.connectRunning(spec.Claim, loc.Sandbox.Generation)
			g.eventually("the role's launcher to report its child to the restarted daemon", func() bool {
				state, connected := r2.launchers.state(spec.Claim, loc.Sandbox.PodUID)
				return connected && state.Child != nil
			})
			if drifted := driftOf(t, g, r2, loc); len(drifted) == 0 {
				t.Fatal("PodDrift of the running pod is empty, so this case proves nothing: the reading below could not be the drift that cleared")
			}

			var (
				drifted runtime.DriftReasons
				err     error
				read    bool
			)
			reading := func() {
				g.eventually("the sandbox store to see the decision naming this pod", func() bool {
					s, err := r2.storedSandbox(sandboxName)
					return err == nil && s != nil && s.mode() == modeRunning && s.Annotations[displacedAnnotation] == loc.Sandbox.PodUID
				})
				if pod := g.pod(sandboxName); pod == nil || string(pod.UID) != loc.Sandbox.PodUID {
					t.Fatalf("the pod of %s went before the reading, so this case reads a pod that is gone rather than one on its way out", sandboxName)
				}
				drifted, err = r2.PodDrift(g.ctx, runtime.Known{Claim: loc.Claim, Locator: &loc})
				read = true
			}
			r2.launchAfterTemplate = func(context.Context, runtime.GatewayClassTarget) { reading() }
			g.connectEveryRole(loc.Sandbox.Name)
			if err := tc.replace(g, r2, loc, spec); err != nil {
				t.Fatalf("the replacement: %v", err)
			}
			if !read {
				reading()
			}
			if !errors.Is(err, runtime.ErrPodDecided) {
				t.Errorf("PodDrift of the pod this decision names = %q, %v; want it read as decided: the pod stands, no round opens over it, and the round that decided it ends on its eviction", drifted, err)
			}
		})
	}
}

func TestReplacePodRecordsTheDecisionAndTheNextLaunchEvictsThePod(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	tester, reviewer := workerSpec(t), testSpec(t, otherToken, claim.RoleReviewer, testTree)
	testerLoc, reviewerLoc := g.spawn(tester), g.spawn(reviewer)
	name := testerLoc.Sandbox.Name

	g.connectEveryRole(name)
	if _, err := g.r.ReplacePod(g.ctx, runtime.Known{Claim: workerToken, Locator: &testerLoc}, stillDue); err != nil {
		t.Fatalf("ReplacePod: %v", err)
	}
	if named := g.sandbox(name).Annotations[displacedAnnotation]; named != testerLoc.Sandbox.PodUID {
		t.Fatalf("the Sandbox names %q as the pod the daemon replaced, want %s", named, testerLoc.Sandbox.PodUID)
	}
	if named := g.sandbox(name).Annotations[roundDisplacedAnnotation]; named != testerLoc.Sandbox.PodUID {
		t.Fatalf("the Sandbox names %q as the pod this round replaced, want %s: it is the mark that tells this replacement from a launch's (PodDrift)",
			named, testerLoc.Sandbox.PodUID)
	}
	if mode := g.sandbox(name).mode(); mode != modeRunning {
		t.Fatalf("the Sandbox is %s after the round's decision, want it running: no write stops a pod in its place", mode)
	}
	if pod := g.pod(name); pod == nil || string(pod.UID) != testerLoc.Sandbox.PodUID {
		t.Fatalf("ReplacePod left pod %v, want %s standing until the next launch evicts it", pod, testerLoc.Sandbox.PodUID)
	}
	for _, loc := range []runtime.Locator{testerLoc, reviewerLoc} {
		obs, err := g.r.Probe(g.ctx, loc)
		if err != nil {
			t.Fatal(err)
		}
		if obs.Kind != runtime.Gone && obs.Kind != runtime.NotRecordedProcess || !obs.Displaced {
			t.Fatalf("%s in the replaced pod: %s, Displaced %t (%s); want its process reported displaced",
				loc.Claim, obs.Kind, obs.Displaced, obs.Detail)
		}
	}

	tester.Generation, tester.BootToken, tester.ResumeSessionFile = 2, "boot-tester-g2", resumeSession
	resumed, err := g.r.Resume(g.ctx, &testerLoc, tester)
	if err != nil {
		t.Fatalf("Resume after the replacement: %v", err)
	}
	if resumed.Sandbox.PodUID == testerLoc.Sandbox.PodUID {
		t.Fatalf("the tester resumed into the replaced pod %s", testerLoc.Sandbox.PodUID)
	}
}

func TestTheLaunchAfterAReplacementProvisionsAPodOnTheConfiguredAccount(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	loc := g.spawn(workerSpec(t))
	r2 := restartedOver(t, g, loc, func(o *Options) { o.Pod.ServiceAccount = otherAccount })
	if drifted := driftOf(t, g, r2, loc); len(drifted) == 0 {
		t.Fatalf("PodDrift of a pod on another account = %q, want the account among its reasons: this is the round that reason opens", drifted)
	}

	g.connectEveryRole(loc.Sandbox.Name)
	if _, err := r2.ReplacePod(g.ctx, runtime.Known{Claim: workerToken, Locator: &loc}, stillDue); err != nil {
		t.Fatalf("ReplacePod: %v", err)
	}
	resumed := resumeTester(t, g, r2, loc)
	if resumed.Sandbox.PodUID == loc.Sandbox.PodUID {
		t.Fatalf("the tester resumed into the replaced pod %s", loc.Sandbox.PodUID)
	}
	pod := g.pod(loc.Sandbox.Name)
	if pod == nil || string(pod.UID) != resumed.Sandbox.PodUID {
		t.Fatalf("the pod of %s is %+v, want the one the launch provisioned (%s)", loc.Sandbox.Name, pod, resumed.Sandbox.PodUID)
	}
	if pod.Spec.ServiceAccountName != otherAccount {
		t.Fatalf("the pod the launch provisioned runs as %q, want the configured %s", pod.Spec.ServiceAccountName, otherAccount)
	}
	if drifted := driftOf(t, g, r2, resumed); len(drifted) > 0 {
		t.Fatalf("the pod the launch provisioned has drifted: %q", drifted)
	}
}

type replacementTaskStore struct {
	*fakeStore
	branches []string
}

func (s *replacementTaskStore) RunningTaskBranches(_ context.Context, project, issue string) ([]string, error) {
	if project != testProject || issue != testTree {
		return nil, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.branches), nil
}

func TestTheLaunchAfterAReplacementRestoresTheTestersTaskCopy(t *testing.T) {
	t.Parallel()
	checkReplacementTaskCopy(t, workerSpec(t), ".sdk", "sdk.txt", ".awaiting-push")
}

func TestTheLaunchAfterAReplacementRestoresTheReviewersTaskCopy(t *testing.T) {
	t.Parallel()
	checkReplacementTaskCopy(t, testSpec(t, otherToken, claim.RoleReviewer, testTree), ".docs.2", "docs.txt", ".waiting-for-push")
}

func TestTheLaunchAfterAReplacementPassesBothRunningBranchesToWorkspaceInit(t *testing.T) {
	t.Parallel()
	store := &replacementTaskStore{fakeStore: newFakeStore()}
	g := newRig(t, nil, withOptions(func(o *Options) { o.Store = store }))
	spec := workerSpec(t)
	original := g.spawn(spec)

	issueBranch := "legion/" + testTree
	store.mu.Lock()
	store.branches = []string{issueBranch + ".docs.2", issueBranch + ".sdk"}
	store.mu.Unlock()

	g.connectEveryRole(original.Sandbox.Name)
	if _, err := g.r.ReplacePod(g.ctx, runtime.Known{Claim: spec.Claim, Locator: &original}, stillDue); err != nil {
		t.Fatalf("ReplacePod: %v", err)
	}
	replacement := g.relaunchOnNewPod(original, &spec)
	pod := g.pod(original.Sandbox.Name)
	if pod == nil || string(pod.UID) != replacement.Sandbox.PodUID {
		t.Fatalf("the replacement launch recorded pod %s, got %+v", replacement.Sandbox.PodUID, pod)
	}
	at := slices.IndexFunc(pod.Spec.InitContainers, func(c corev1.Container) bool {
		return c.Name == "workspace-init"
	})
	if at < 0 {
		t.Fatal("the replacement pod has no workspace-init container")
	}
	const want = "legion/LEGION-208.docs.2\nlegion/LEGION-208.sdk"
	if got := envOf(pod.Spec.InitContainers[at])["LEGION_WORKSPACE_TASK_BRANCHES"]; got != want {
		t.Errorf("replacement workspace-init gets running task branches %q, want %q", got, want)
	}
}

func checkReplacementTaskCopy(t *testing.T, spec runtime.SpawnSpec, suffix, file, unpublishedSuffix string) {
	t.Helper()
	store := &replacementTaskStore{fakeStore: newFakeStore()}
	g := newRig(t, nil, withOptions(func(o *Options) { o.Store = store }))
	local := newInitRigOf(t, buildLegion(t), goldenOptions())
	agent := local.agent()
	git, jj := filepath.Join(local.bin, "git"), filepath.Join(local.bin, "jj")
	seed, origin := filepath.Join(local.root, "seed"), local.github.remote
	publish := func(branch, file string) string {
		t.Helper()
		agent.Run(seed, git, "checkout", "--quiet", "--detach", "main")
		writeFile(t, filepath.Join(seed, file), file+"\n")
		agent.Run(seed, git, "add", "--", file)
		agent.Run(seed, git, "-c", "user.name=Legion test", "-c", "user.email=legion-test@example.invalid", "commit", "--quiet", "-m", file)
		agent.Run(seed, git, "push", "--quiet", origin, "HEAD:refs/heads/"+branch)
		return agent.Run(seed, git, "--git-dir="+origin, "rev-parse", "refs/heads/"+branch)
	}
	standing := func(dir string) string {
		t.Helper()
		return strings.TrimSpace(agent.Out(dir, jj, "log", "-r", "@-", "--no-graph", "-T", "commit_id"))
	}

	issueBranch := "legion/" + testTree
	issueHead := publish(issueBranch, "issue.txt")
	originalLoc := g.spawn(spec)
	name := originalLoc.Sandbox.Name
	original, err := local.create(g.pod(name).Spec)
	if err != nil {
		t.Fatalf("allocate the original pod's disk: %v", err)
	}

	taskBranch := issueBranch + suffix
	taskHead := publish(taskBranch, file)
	publish(issueBranch+".finished", "finished.txt")
	branches := []string{taskBranch, issueBranch + unpublishedSuffix}
	slices.Sort(branches)
	store.mu.Lock()
	store.branches = branches
	store.mu.Unlock()

	g.connectEveryRole(name)
	if _, err := g.r.ReplacePod(g.ctx, runtime.Known{Claim: spec.Claim, Locator: &originalLoc}, stillDue); err != nil {
		t.Fatalf("ReplacePod: %v", err)
	}
	local.delete(original)
	g.autoStart.Store(false)
	g.commandsMu.Lock()
	clear(g.wanted)
	g.commandsMu.Unlock()
	spec = nextGeneration(spec, spec.Generation+1)
	spec.ResumeSessionFile = resumeSession
	type resumeResult struct {
		loc runtime.Locator
		err error
	}
	resumed := make(chan resumeResult, 1)
	go func() {
		loc, err := g.r.Resume(g.ctx, &originalLoc, spec)
		resumed <- resumeResult{loc: loc, err: err}
	}()
	g.eventually("the launch to evict the pod the round recorded and the controller to make the next", func() bool {
		pod := g.pod(name)
		return pod != nil && string(pod.UID) != originalLoc.Sandbox.PodUID
	})
	g.pendingPod(name, initializing)
	pod := g.pod(name)
	if string(pod.UID) == originalLoc.Sandbox.PodUID {
		t.Fatalf("the launch is still using the original pod %s", pod.UID)
	}
	replacement, err := local.start(pod.Spec)
	if err != nil {
		t.Fatalf("run the replacement pod's workspace init: %v", err)
	}
	issue := replacement.workspace(testTree)
	listed := agent.Out(issue, git, "worktree", "list", "--porcelain", "-z")
	locked := make(map[string]bool)
	for block := range strings.SplitSeq(listed, "\x00\x00") {
		line, fields, _ := strings.Cut(block, "\x00")
		if dir, ok := strings.CutPrefix(line, "worktree "); ok {
			locked[dir] = slices.ContainsFunc(strings.Split(fields, "\x00"), func(field string) bool {
				return field == "locked" || strings.HasPrefix(field, "locked ")
			})
		}
	}
	for _, copy := range []struct{ dir, file, head string }{
		{issue, "issue.txt", issueHead},
		{issue + suffix, file, taskHead},
	} {
		if _, err := os.Stat(copy.dir); err != nil {
			t.Errorf("replacement init did not restore working copy %s: %v", copy.dir, err)
			continue
		}
		if err := fileHolds(filepath.Join(copy.dir, copy.file), copy.file+"\n"); err != nil {
			t.Errorf("replacement checkout: %v", err)
		}
		marker := filepath.Join(copy.dir, ".jj", "legion-created")
		if info, err := os.Stat(marker); err != nil || !info.Mode().IsRegular() {
			t.Errorf("replacement working copy has no creation marker at %s: info %v, error %v", marker, info, err)
		}
		top := agent.Run(copy.dir, git, "rev-parse", "--show-toplevel")
		if !locked[top] {
			t.Errorf("replacement working copy %s is missing a locked Git worktree in %q", copy.dir, listed)
		}
		if got := standing(copy.dir); got != copy.head {
			t.Errorf("handoff from %s reads @- as %s, want the published branch head %s", copy.dir, got, copy.head)
		}
	}
	if _, err := os.Stat(issue + ".finished"); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("replacement init left a working copy for the finished task: stat error %v", err)
	}
	if _, err := os.Stat(issue + unpublishedSuffix); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("replacement init left a working copy for the unpublished task: stat error %v", err)
	}
	g.update(pod, func(p *corev1.Pod) { p.Status = runningStatusOf(p.Spec) })
	g.connect(spec.Claim)
	got := testwait.Receive(t, string(spec.Role)+" resume after workspace init", resumed)
	if got.err != nil || got.loc.Sandbox == nil || got.loc.Sandbox.PodUID != string(pod.UID) {
		t.Fatalf("the %s resumed as %+v, error %v, want the replacement pod %s", spec.Role, got.loc, got.err, pod.UID)
	}
}

func TestReplacePodAsksWhetherItIsStillDueBeforeItRecordsItsDecision(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	loc := g.spawn(workerSpec(t))
	name := loc.Sandbox.Name
	known := runtime.Known{Claim: workerToken, Locator: &loc}

	refused := errors.New("a worker of the round started a turn")
	asked := 0
	if _, err := g.r.ReplacePod(g.ctx, known, func(context.Context) error {
		asked++
		if mode := g.sandbox(name).mode(); mode == modeSuspended {
			t.Errorf("the Sandbox is already %s when the replacement is asked whether it is due", mode)
		}
		return refused
	}); !errors.Is(err, refused) {
		t.Fatalf("ReplacePod of a replacement no longer due = %v, want %v", err, refused)
	}
	if asked != 1 {
		t.Fatalf("the replacement asked whether it was due %d times, want once", asked)
	}
	if mode := g.sandbox(name).mode(); mode == modeSuspended {
		t.Fatalf("the Sandbox is %s after a replacement that was no longer due", mode)
	}
	if named := g.sandbox(name).Annotations[displacedAnnotation]; named != "" {
		t.Fatalf("the Sandbox names %q as a pod the daemon replaced, want none", named)
	}
	if pod := g.pod(name); pod == nil || string(pod.UID) != loc.Sandbox.PodUID {
		t.Fatalf("the pod of a replacement that was no longer due is %+v, want %s still running", pod, loc.Sandbox.PodUID)
	}

	g.connectEveryRole(name)
	if _, err := g.r.ReplacePod(g.ctx, known, func(context.Context) error { return nil }); err != nil {
		t.Fatalf("ReplacePod of a replacement still due: %v", err)
	}
	if s := g.sandbox(name); s.mode() != modeRunning || s.Annotations[roundDisplacedAnnotation] != loc.Sandbox.PodUID {
		t.Fatalf("the Sandbox is %s naming %q for its round after a replacement that was still due, want it running and naming %s",
			s.mode(), s.Annotations[roundDisplacedAnnotation], loc.Sandbox.PodUID)
	}
}

func TestReplacePodIsANoOpWithoutThePodTheLocatorRecords(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	loc := g.spawn(workerSpec(t))
	name := loc.Sandbox.Name
	if _, err := g.r.ReplacePod(g.ctx, runtime.Known{Claim: workerToken}, stillDue); err != nil {
		t.Fatalf("ReplacePod of a claim running nowhere: %v", err)
	}

	suspendSandbox(t, g, g.r, name)
	g.clearActions()
	if _, err := g.r.ReplacePod(g.ctx, runtime.Known{Claim: workerToken, Locator: &loc}, stillDue); err != nil {
		t.Fatalf("ReplacePod of a suspended sandbox: %v", err)
	}
	if wrote := g.writes(); len(wrote) > 0 {
		t.Fatalf("ReplacePod of a suspended sandbox wrote %v", wrote)
	}
	if named := g.sandbox(name).Annotations[displacedAnnotation]; named != "" {
		t.Fatalf("the suspended Sandbox names %q as a pod the daemon replaced, want none", named)
	}

	gone := newRig(t, nil)
	goneLoc := gone.spawn(workerSpec(t))
	if err := gone.dyn.Tracker().Delete(sandboxGVR, testNamespace, goneLoc.Sandbox.Name); err != nil {
		t.Fatal(err)
	}
	gone.eventually("the sandbox store to see it gone", func() bool {
		s, err := gone.r.storedSandbox(goneLoc.Sandbox.Name)
		return err == nil && s == nil
	})
	if _, err := gone.r.ReplacePod(gone.ctx, runtime.Known{Claim: workerToken, Locator: &goneLoc}, stillDue); err != nil {
		t.Fatalf("ReplacePod of an absent sandbox: %v", err)
	}
}

func TestReplaceIssuePodRecordsTheRoundsDecisionUnderItsLaunchTurn(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	asked := 0
	notAsked := func(context.Context) error {
		asked++
		return errors.New("a replacement with no pod of its round to end asked whether it was due")
	}
	if _, err := g.r.ReplaceIssuePod(g.ctx, "LEGION-999", "uid-pod-of-no-sandbox", notAsked); err != nil {
		t.Fatalf("ReplaceIssuePod of an issue with no Sandbox: %v", err)
	}

	loc := g.spawn(workerSpec(t))
	name, pod := loc.Sandbox.Name, loc.Sandbox.PodUID
	g.clearActions()
	if _, err := g.r.ReplaceIssuePod(g.ctx, testTree, "uid-pod-of-another-round", notAsked); err != nil {
		t.Fatalf("ReplaceIssuePod of a pod the Sandbox does not hold: %v", err)
	}
	if wrote := g.writes(); len(wrote) > 0 {
		t.Fatalf("ReplaceIssuePod of a pod the Sandbox does not hold wrote %v", wrote)
	}

	refused := errors.New("a launch into the pod is in a decision")
	turnHeld := false
	if _, err := g.r.ReplaceIssuePod(g.ctx, testTree, pod, func(ctx context.Context) error {
		waited, done := context.WithTimeout(ctx, 50*time.Millisecond)
		defer done()
		release, err := g.r.lockPod(waited, name)
		if err == nil {
			release()
		}
		turnHeld = err != nil
		if mode := g.sandbox(name).mode(); mode == modeSuspended {
			t.Errorf("the Sandbox is already %s when the replacement asks whether it is due", mode)
		}
		return refused
	}); !errors.Is(err, refused) {
		t.Fatalf("ReplaceIssuePod of a replacement no longer due = %v, want %v", err, refused)
	}
	if !turnHeld {
		t.Fatal("the pod's launch turn was free while the replacement asked whether it is due, want the replacement to hold it")
	}
	if wrote := g.writes(); len(wrote) > 0 {
		t.Fatalf("ReplaceIssuePod of a replacement no longer due wrote %v", wrote)
	}
	if p := g.pod(name); p == nil || string(p.UID) != pod {
		t.Fatalf("the pod of a replacement no longer due is %+v, want %s still running", p, pod)
	}

	g.connectEveryRole(name)
	if _, err := g.r.ReplaceIssuePod(g.ctx, testTree, pod, stillDue); err != nil {
		t.Fatalf("ReplaceIssuePod of a replacement still due: %v", err)
	}
	markStored(g, g.r, name, roundDisplacedAnnotation, pod)
	s := g.sandbox(name)
	if s.mode() != modeRunning || s.Annotations[displacedAnnotation] != pod || s.Annotations[roundDisplacedAnnotation] != pod {
		t.Fatalf("the Sandbox after the round's decision is %s naming %q displaced and %q replaced by its round, want it running naming %s for both",
			s.mode(), s.Annotations[displacedAnnotation], s.Annotations[roundDisplacedAnnotation], pod)
	}
	if p := g.pod(name); p == nil || string(p.UID) != pod {
		t.Fatalf("the round's decision left pod %+v, want %s standing until the next launch evicts it", p, pod)
	}
	if evicted := evictionsOf(g); len(evicted) > 0 {
		t.Fatalf("the round's decision asked to evict %v, want nothing before the next launch", evicted)
	}

	g.clearActions()
	if _, err := g.r.ReplaceIssuePod(g.ctx, testTree, pod, notAsked); err != nil {
		t.Fatalf("ReplaceIssuePod of a pod whose round's decision stands: %v", err)
	}
	if wrote := g.writes(); len(wrote) > 0 {
		t.Fatalf("ReplaceIssuePod of a pod whose round's decision stands wrote %v", wrote)
	}
	if asked != 0 {
		t.Fatalf("a replacement with no pod of its round to end asked whether it was due %d times, want never", asked)
	}
}

func TestPodDriftAndReplacePodRefuseALocatorTheRuntimeDidNotMint(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	loc := g.spawn(workerSpec(t))
	elsewhere := loc
	sandboxOf := *loc.Sandbox
	sandboxOf.Namespace = "another-namespace"
	elsewhere.Sandbox = &sandboxOf
	known := runtime.Known{Claim: workerToken, Locator: &elsewhere}
	if _, err := g.r.PodDrift(g.ctx, known); err == nil {
		t.Error("PodDrift of a locator in another namespace was answered")
	}
	if _, err := g.r.ReplacePod(g.ctx, known, stillDue); err == nil {
		t.Error("ReplacePod of a locator in another namespace acted")
	}
}

func stillDue(context.Context) error { return nil }

func slotsDriftOf(t *testing.T, ctx context.Context, r *Runtime, issue, podUID string) []string {
	t.Helper()
	drifted, err := r.PodSlotsDrift(ctx, issue, podUID)
	if err != nil {
		t.Fatalf("PodSlotsDrift %s: %v", issue, err)
	}
	for _, reason := range drifted {
		if reason.Kind != runtime.DriftRoles {
			t.Errorf("PodSlotsDrift %s gives %q of the kind %q, want %q", issue, reason.Text, reason.Kind, runtime.DriftRoles)
		}
	}
	return drifted.Texts()
}

func TestAPodThatLacksASlotOfItsPlanDrifts(t *testing.T) {
	t.Parallel()
	want := "slots architect, planner, implementer, tester, reviewer, merger, now architect, planner, implementer, tester, reviewer, merger, implementer-2"
	g := newRig(t, nil, withPlanAgents(map[claim.Agent]claim.Role{"implementer": claim.RoleImplementer, "reviewer": claim.RoleReviewer}))
	loc := g.spawn(testSpec(t, deploymentImplementer, claim.RoleImplementer, testTree))
	if drifted := slotsDriftOf(t, g.ctx, g.r, testTree, loc.Sandbox.PodUID); len(drifted) > 0 {
		t.Fatalf("PodSlotsDrift of a pod built with every slot of its plan = %q, want nothing", drifted)
	}
	g.store.plan(testTree, map[claim.Agent]claim.Role{
		"implementer": claim.RoleImplementer, "reviewer": claim.RoleReviewer, "implementer-2": claim.RoleImplementer,
	})
	if drifted := slotsDriftOf(t, g.ctx, g.r, testTree, loc.Sandbox.PodUID); !slices.Equal(drifted, []string{want}) {
		t.Errorf("PodSlotsDrift once the plan names implementer-2 = %q, want %q", drifted, want)
	}
	if drifted := slotsDriftOf(t, g.ctx, g.r, testTree, "another-uid"); len(drifted) > 0 {
		t.Errorf("PodSlotsDrift of another uid than the live pod's = %q, want nothing: the answer binds to the round's pod", drifted)
	}

	held := newRig(t, nil, withPlanAgents(map[claim.Agent]claim.Role{"implementer-2": claim.RoleImplementer, "implementer-3": claim.RoleImplementer}))
	kept := held.spawn(testSpec(t, deploymentImplementer, claim.RoleImplementer, testTree))
	held.store.plan(testTree, map[claim.Agent]claim.Role{"implementer-3": claim.RoleImplementer})
	if drifted := slotsDriftOf(t, held.ctx, held.r, testTree, kept.Sandbox.PodUID); len(drifted) > 0 {
		t.Errorf("PodSlotsDrift of a pod holding a slot its plan no longer names, its plan still naming another the pod holds = %q, want nothing", drifted)
	}
}

func TestAPodUnderASuspendedSandboxDoesNotDriftOnItsSlots(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withPlanAgents(map[claim.Agent]claim.Role{"implementer": claim.RoleImplementer, "reviewer": claim.RoleReviewer}))
	g.suspendDelay.Store(int64(time.Minute))
	loc := g.spawn(testSpec(t, deploymentImplementer, claim.RoleImplementer, testTree))
	name := loc.Sandbox.Name
	g.store.plan(testTree, map[claim.Agent]claim.Role{
		"implementer": claim.RoleImplementer, "reviewer": claim.RoleReviewer, "implementer-2": claim.RoleImplementer,
	})
	if drifted := slotsDriftOf(t, g.ctx, g.r, testTree, loc.Sandbox.PodUID); len(drifted) == 0 {
		t.Fatal("PodSlotsDrift of the running pod, its plan naming implementer-2, is empty, so this case proves nothing: nothing below could be read as the drift that cleared")
	}

	if _, err := g.r.suspendAnnotating(g.ctx, g.sandbox(name), displacing(types.UID(loc.Sandbox.PodUID), roundReplacement, "")); err != nil {
		t.Fatalf("suspend the sandbox as this round's replacement does: %v", err)
	}
	g.eventually("the sandbox store to see it suspended for this round", func() bool {
		s, err := g.r.storedSandbox(name)
		return err == nil && s != nil && s.mode() == modeSuspended && s.Annotations[roundDisplacedAnnotation] == loc.Sandbox.PodUID
	})
	if pod := g.pod(name); pod == nil || string(pod.UID) != loc.Sandbox.PodUID {
		t.Fatalf("the pod of %s went while its sandbox was suspended, so this case reads a pod that is gone rather than one on its way out", name)
	}
	before := g.store.planReadCount()
	if drifted, err := g.r.PodSlotsDrift(g.ctx, testTree, loc.Sandbox.PodUID); err != nil || len(drifted) > 0 {
		t.Errorf("PodSlotsDrift of a pod under a suspended sandbox = %q, %v; want nothing", drifted, err)
	}
	if reads := g.store.planReadCount() - before; reads != 0 {
		t.Errorf("PodSlotsDrift of a pod under a suspended sandbox read the issue's plan %d times, want none", reads)
	}
}

func TestPodSlotsDriftReturnsADecodeErrorOfTheSandbox(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withPlanAgents(map[claim.Agent]claim.Role{"implementer-2": claim.RoleImplementer}))
	name, err := issueSandboxName(g.r.project, testTree)
	if err != nil {
		t.Fatal(err)
	}
	bad := &unstructured.Unstructured{Object: map[string]any{
		"metadata": map[string]any{"name": name, "namespace": g.r.namespace},
		"spec":     "not a sandbox spec",
	}}
	if err := g.r.sandboxes.GetStore().Add(bad); err != nil {
		t.Fatalf("seed a Sandbox that cannot be decoded: %v", err)
	}
	if _, err := g.r.PodSlotsDrift(g.ctx, testTree, "any-uid"); err == nil {
		t.Error("PodSlotsDrift of a Sandbox that cannot be decoded = nil, want the decode error so the caller reads the pod as unread")
	}
}
