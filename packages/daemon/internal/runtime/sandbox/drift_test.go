package sandbox

import (
	"context"
	"encoding/json"
	"errors"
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

// driftOf is why loc's pod has drifted from the configuration r would build one from now
// (PodDrift). A runtime that cannot be asked fails the test: an error is never a statement that
// something drifted.
//
// PodDrift reads loc's Sandbox and the pod of the same name from r's informer stores. A write gets
// to those stores through the watch, after the API has it. Thus driftOf first waits until r's
// stores hold the Sandbox and the pod that g's trackers hold, within a minute (testwait.Bounded). Where
// the tracker holds no such pod, the wait holds until the store holds none too. Without
// the wait, a test that reads a write from the tracker can ask PodDrift about the Sandbox before
// that write (TestAKeptPodRecordsAndTellsTheManifestItsReconnectedLauncherWasServed). The wait
// compares the two decoded objects and not their resourceVersions, because a write to the fake
// does not move the resourceVersion: "the fake tracker keeps whatever version an object carries"
// (controller_test.go, setResourceVersion), and "the fake's tracker leaves the version alone"
// (lifecycle_test.go, versionedTracker). Stores that already hold the trackers' objects give the
// answer they gave before this wait.
func driftOf(t *testing.T, g *rig, r *Runtime, loc runtime.Locator) []string {
	t.Helper()
	drifted := driftReasonsOf(t, g, r, loc)
	if drifted == nil {
		return nil
	}
	return drifted.Texts()
}

// driftReasonsOf is driftOf's reading with each reason's kind.
func driftReasonsOf(t *testing.T, g *rig, r *Runtime, loc runtime.Locator) runtime.DriftReasons {
	t.Helper()
	name := loc.Sandbox.Name
	// differs names what the stores held unlike the trackers at the last read: the Sandbox, the
	// pod, or both.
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

// operatorVolume is an operator's own volume (runtime.kubernetes.pod.volumes), and operatorMount a
// mount of it: what an operator adds to every pod Legion runs, and two of the keys a pod's
// recorded shape holds.
var (
	operatorVolume = corev1.Volume{Name: "operator-extra", VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{
		LocalObjectReference: corev1.LocalObjectReference{Name: "legion-operator-extra"},
	}}}
	operatorMount = corev1.VolumeMount{Name: operatorVolume.Name, MountPath: "/etc/legion-operator-extra", ReadOnly: true}
)

// withOperatorVolume adds the operator's volume, and withOperatorMount its mount as well: a mount
// is only ever configured beside the volume it names.
func withOperatorVolume(o *Options) { o.Pod.Volumes = append(o.Pod.Volumes, operatorVolume) }

func withOperatorMount(o *Options) {
	withOperatorVolume(o)
	o.Pod.VolumeMounts = append(o.Pod.VolumeMounts, operatorMount)
}

// movedReservation is the issue pod's reservation with another CPU request, the kind's own and
// nothing the daemon derives.
func movedReservation(o *Options) {
	resources := reservations()
	resources.Issue.Requests[corev1.ResourceCPU] = resource.MustParse("5")
	resources.Issue.Limits[corev1.ResourceCPU] = resource.MustParse("5")
	o.Resources = resources
}

// testConfigDigest and nextConfigDigest are two values of runtime.kubernetes.pod.config_digest,
// the deployment's identity of the startup data its pods read: the one a pod is built under and
// the one a deployment that changed that data supplies.
const (
	testConfigDigest = "b52058c35b5e3cf53ac2ced04fa24807860de6d7f0b99a49a07325c4f109972b"
	nextConfigDigest = "e0bdfc8539f6b877208e91f8661cb683f06b09ff75aedc8f7387a0c0a6d1bbf7"
)

// withConfigDigest is a deployment that supplies digest as its config_digest, "" for none.
func withConfigDigest(digest string) func(*Options) {
	return func(o *Options) { o.Pod.ConfigDigest = digest }
}

// shapedOptions are the configuration whose shapes
// TestPodShapeRecordsTheConfigurationAPodIsBuiltFrom pins: an issue reservation, a disk size and an
// operator volume and mount of the test's own.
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

// The shapes a pod built under shapedOptions records. shapedGVisorShape is a gVisor issue pod's,
// byte for byte what every release before the sandbox setting recorded for that configuration, so
// a pod those releases left running is read against it
// (TestAGVisorPodRecordedBeforeThisReleaseReadsNoDrift). The three after it are a microVM issue
// pod's under testMicroVM's block, under that block naming no metadata endpoint, and under that
// block with keep_volume on (keptMicroVM), the one shape that records the setting. The last is the
// controller's pod's in a microVM under testMicroVM's block, on the controller's own reservation,
// which names no storage class: its disk stays on runtime.kubernetes.storage_class. Each microVM
// shape records the runtime's default RuntimeClass and guest memory, since testMicroVM's block
// names neither.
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

// testMicroVMSandboxShape is the sandbox member a microVM pod under testMicroVM's block records,
// as a drift reason names it (shapeValue).
const testMicroVMSandboxShape = `{"runtime_class":"microvm","default_memory":256,"compute_class":"example-microvm","storage_class":"example-microvm-rwo",` +
	`"metadata":{"workload_pool":"example-project.svc.id.goog",` +
	`"identity_provider":"https://container.googleapis.com/v1/projects/example-project/locations/us-central1/clusters/example-cluster"}}`

// The keys of the four shapes a runtime builds its pods from (podShapes): an issue pod's and the
// controller's pod's, each in either sandbox.
var (
	issueInGVisor       = podShapeKey{kind: issuePod{}, sandbox: SandboxGVisor}
	issueInMicroVM      = podShapeKey{kind: issuePod{}, sandbox: SandboxMicroVM}
	controllerInGVisor  = podShapeKey{kind: controllerPod{}, sandbox: SandboxGVisor}
	controllerInMicroVM = podShapeKey{kind: controllerPod{}, sandbox: SandboxMicroVM}
)

// sandboxBlock is a runtime.kubernetes.sandbox of type kind naming testMicroVM's block, its
// canary list naming canaries.
func sandboxBlock(kind SandboxType, canaries ...string) func(*Options) {
	return func(o *Options) {
		o.Sandbox = SandboxConfig{Type: kind, CanaryIssues: canaries, MicroVM: testMicroVM()}
	}
}

// A pod's recorded shape is the configuration it was built from, in a fixed field order, each
// value as the operator wrote it: the image, the kind's own reservation, the operator's volumes and
// mounts, the disk, and, for a microVM pod alone, where it runs — the RuntimeClass and the guest
// memory the microvm block names, which it renders, and the block's ComputeClass, StorageClass,
// keep_volume where it is on, and metadata endpoint, which a block naming none leaves out. The
// controller's microVM pod records no StorageClass and no keep_volume: its disk stays on
// runtime.kubernetes.storage_class (diskSpec), and it keeps the volume its Sandbox owns whatever
// keep_volume says (keptVolume), so neither key is in its shape. A
// gVisor pod records no sandbox at all, beside a microvm block or without one, keep_volume on or
// off, so its shape is the one every release before the sandbox setting recorded. It is pinned
// whole because it is what every later daemon compares a running pod against: a change of
// spelling here reads as drift on every pod of the fleet at once.
func TestPodShapeRecordsTheConfigurationAPodIsBuiltFrom(t *testing.T) {
	t.Parallel()
	withoutMetadata := testMicroVM()
	withoutMetadata.Metadata = nil
	// roomy names its own runtime class and guest memory; roomyShape is what a microVM pod under it
	// records, testMicroVM's class and memory replaced by the two it names.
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

// The deployment's config_digest is the last member of the shape of every pod it builds, an issue
// pod's and the controller's, in either sandbox, written as the deployment supplied it. A
// deployment that supplies none records each shape byte for byte as every release before the key
// recorded it, the pinned shapes above among them, so the key's arrival drifts no pod.
func TestPodShapeRecordsTheConfigDigestADeploymentSupplies(t *testing.T) {
	t.Parallel()
	shaped := func(digest string) *Runtime {
		t.Helper()
		opts := testOptions()
		shapedOptions(&opts)
		opts.Sandbox = SandboxConfig{Type: SandboxMicroVM, MicroVM: testMicroVM()}
		withConfigDigest(digest)(&opts)
		r, err := configure(opts)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	without, with := shaped(""), shaped(testConfigDigest)
	// pinned is the shape a deployment with no digest records for each key, byte for byte, where a
	// constant above pins it; the controller's gVisor shape is pinned by no constant.
	for key, pinned := range map[podShapeKey]string{
		issueInGVisor: shapedGVisorShape, issueInMicroVM: shapedMicroVMShape,
		controllerInGVisor: "", controllerInMicroVM: shapedControllerMicroVMShape,
	} {
		bare := without.podShapes[key]
		if pinned != "" && bare != pinned {
			t.Errorf("%T in %s with no config_digest records\n%s\nwant the shape recorded before the key existed\n%s", key.kind, key.sandbox, bare, pinned)
		}
		if strings.Contains(bare, "config_digest") {
			t.Errorf("%T in %s with no config_digest records %s, want no config_digest member", key.kind, key.sandbox, bare)
		}
		want := strings.TrimSuffix(bare, "}") + `,"config_digest":"` + testConfigDigest + `"}`
		if got := with.podShapes[key]; got != want {
			t.Errorf("%T in %s under a config_digest records\n%s\nwant\n%s", key.kind, key.sandbox, got, want)
		}
	}
}

// Two configurations that mean the same must never encode differently, or every pod of the fleet
// reads as drifted the moment a daemon restarts: a reservation's keys written in another order
// encode the same, since Go sorts a map's keys; a quantity the operator spelled 8192Mi encodes as
// the 8Gi another deployment wrote, since a resource.Quantity carries its own canonical spelling;
// and one configuration encodes the same every time it is asked. Equal shapes are read as no
// drift, whichever spelling each side was written in. A role the deployment defines is no part of
// the shape: a runtime that defines one encodes what the release before the roles of a deployment
// did.
func TestPodShapeEncodesEqualConfigurationsIdentically(t *testing.T) {
	t.Parallel()
	spelled := func(cpu, memory, storage, disk string, keys ...corev1.ResourceName) *Runtime {
		t.Helper()
		opts := testOptions()
		requests, limits := corev1.ResourceList{}, corev1.ResourceList{}
		// The keys are set in the order the caller names them, which a map does not keep.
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
	if podShape(first, issuePod{}, nil) != podShape(again, issuePod{}, nil) {
		t.Fatalf("two spellings of one configuration encode differently:\n%s\n%s", podShape(first, issuePod{}, nil), podShape(again, issuePod{}, nil))
	}
	if got, repeated := podShape(first, issuePod{}, nil), podShape(first, issuePod{}, nil); got != repeated {
		t.Fatalf("one configuration encodes differently twice:\n%s\n%s", got, repeated)
	}

	// The same amounts, spelled otherwise: the quantities are canonical, so the text is the same
	// and the pod has drifted from nothing.
	otherwise := spelled("2", "8192Mi", "6144Mi", "204800Mi", keys...)
	if podShape(first, issuePod{}, nil) != podShape(otherwise, issuePod{}, nil) {
		t.Fatalf("the same amounts spelled otherwise encode differently:\n%s\n%s", podShape(first, issuePod{}, nil), podShape(otherwise, issuePod{}, nil))
	}
	built := &sandbox{Spec: sandboxSpec{PodTemplate: podTemplate{
		Metadata: podMetadata{Annotations: map[string]string{podShapeAnnotation: podShape(first, issuePod{}, nil)}},
	}}}
	if drifted := podShapeDrift(built, podShape(otherwise, issuePod{}, nil)); len(drifted) > 0 {
		t.Errorf("podShapeDrift = %q, want nothing: the same amounts spelled otherwise are the same configuration", drifted)
	}

	// A runtime whose deployment defines a role of its own records the shape the release before
	// the roles of a deployment wrote, byte for byte: a role added to the deployment moves no pod's
	// recorded shape, so it has no Sandbox decoded and no shape drift read, and the roles a pod was
	// built with are read off the live pod alone (rolesDrift).
	opts := testOptions()
	withChecker(&opts)
	deployed, err := configure(opts)
	if err != nil {
		t.Fatal(err)
	}
	before, err := json.Marshal(struct {
		Image     string                      `json:"image"`
		Resources corev1.ResourceRequirements `json:"resources"`
		Volumes   []corev1.Volume             `json:"volumes,omitempty"`
		Mounts    []corev1.VolumeMount        `json:"mounts,omitempty"`
		Disk      string                      `json:"disk"`
	}{deployed.image, deployed.resources.Issue, deployed.pod.Volumes, deployed.pod.VolumeMounts, deployed.volumeSize.String()})
	if err != nil {
		t.Fatal(err)
	}
	if got := podShape(deployed, issuePod{}, nil); got != string(before) {
		t.Errorf("the shape of a runtime whose deployment defines the checker = %s, want the release before's %s", got, before)
	}
	// A recorded shape that holds a key no field of podShapeRecord reads, such as `roles`, decodes,
	// and reads as no drift: neither one that breaks nor a shape that cannot be read.
	withRoles := &sandbox{Spec: sandboxSpec{PodTemplate: podTemplate{Metadata: podMetadata{Annotations: map[string]string{
		podShapeAnnotation: strings.TrimSuffix(string(before), "}") + `,"roles":["checker"]}`,
	}}}}}
	if drifted := podShapeDrift(withRoles, podShape(deployed, issuePod{}, nil)); len(drifted) > 0 {
		t.Errorf("podShapeDrift of a shape that still records the checker = %+v, want no reason", drifted)
	}
	if podImageDrift(withRoles, podShape(deployed, issuePod{}, nil)) {
		t.Error("podImageDrift of a shape that still records the checker = true, want false: its image is the configured one")
	}
}

// The cache trimmer's settings are no part of a pod's recorded shape: no running pod is built from
// them — its launcher is told them afresh on the answer to every hello, a reconnect after a daemon
// restart included (LauncherResolver) — so a pod whose annotation was written before any were
// configured has drifted from nothing. Were they recorded, the deploy that configured them would
// read every pod of the fleet as drifted at once and replace it.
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
	// Each shape a pod is built from: either kind in gVisor, and either kind in a microVM.
	for _, shape := range []struct {
		kind    podKind
		microVM *MicroVM
	}{{issuePod{}, nil}, {controllerPod{}, nil}, {issuePod{}, testMicroVM()}, {controllerPod{}, testMicroVM()}} {
		if podShape(none, shape.kind, shape.microVM) != podShape(trimming, shape.kind, shape.microVM) {
			t.Fatalf("%T (microvm %v) encodes differently once the trimmer is configured:\n%s\n%s", shape.kind, shape.microVM != nil,
				podShape(none, shape.kind, shape.microVM), podShape(trimming, shape.kind, shape.microVM))
		}
	}
	// The fixture pod's annotation predates this change, read by a daemon that has settings now.
	built := &sandbox{Spec: sandboxSpec{PodTemplate: podTemplate{
		Metadata: podMetadata{Annotations: map[string]string{podShapeAnnotation: podShape(none, issuePod{}, nil)}},
	}}}
	if drifted := podShapeDrift(built, podShape(trimming, issuePod{}, nil)); len(drifted) > 0 {
		t.Errorf("podShapeDrift = %q, want nothing: the trimmer's settings are no part of a pod's shape", drifted)
	}
}

// A pod a launch just created has drifted from nothing: the single highest-consequence failure of
// this rule is a false positive, which would open an update round over every pod of the fleet at
// once. It holds for a pod of either kind, for an issue pod with the operator's own volumes and
// mounts on it, and for a pod built under the deployment's config_digest, which matches it.
func TestPodDriftIsNothingForAPodALaunchJustCreated(t *testing.T) {
	t.Parallel()
	for name, options := range map[string][]rigOption{
		"a bare deployment":                 nil,
		"with the operator's volume":        {withOptions(withOperatorVolume)},
		"with the operator's volume mounts": {withOptions(withOperatorMount)},
		"under a config_digest":             {withOptions(withConfigDigest(testConfigDigest))},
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

// Each key of a pod's shape reads as drifted on its own, and the reason names that key: a daemon
// restarted onto another image, another reservation for the issue pod, an operator volume or mount
// added, another disk size, or another config_digest, over the pod the release before it left
// running. A deployment restarted on the configuration it already ran has drifted from nothing.
// The config_digest is read one way: a pod built under no digest, whose recorded shape has no
// member for it, has drifted from a digest the deployment now supplies, and a deployment that
// supplies none, having supplied one, has drifted no pod.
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
		"another config_digest":    {withConfigDigest(testConfigDigest), withConfigDigest(nextConfigDigest), "config_digest"},
		"a config_digest set":      {func(*Options) {}, withConfigDigest(testConfigDigest), "config_digest"},
		"the same config_digest":   {withConfigDigest(testConfigDigest), withConfigDigest(testConfigDigest), ""},
		"a config_digest dropped":  {withConfigDigest(testConfigDigest), func(*Options) {}, ""},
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

// A Sandbox whose stored template records no shape was written before this release, so there is
// nothing to say what its pod was built from: it is compared by image alone, exactly as a pod is,
// and by the roles its launcher names against the roles it is read for, here the tester's
// (rolesDrift). A moved reservation, operator volume or mount, disk size or config_digest on it is
// no drift — a guess there would replace pods no operator changed — and a moved image is.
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
		"a config_digest supplied": {func(*Options) {}, withConfigDigest(testConfigDigest), false},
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

// forgetPodShape drops the shape annotation from the stored Sandbox's pod template, leaving the
// Sandbox a release before this one wrote, and waits for the store the runtime reads to hold it.
func forgetPodShape(t *testing.T, g *rig, r *Runtime, name string) {
	t.Helper()
	holdPodShape(t, g, r, name, "")
}

// holdPodShape sets the shape annotation of the stored Sandbox's pod template to shape, as the
// release that built its pod recorded it, or drops it where shape is empty, and waits for the store
// the runtime reads to hold it.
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

// A gVisor pod records no sandbox (podShapeRecord.Sandbox), so the shape every release before the
// sandbox setting recorded — held here as that release wrote it, a literal — is the one a gVisor
// pod built now records, byte for byte, and the sandbox setting's arrival opens no round over any
// pod those releases left running: not on a deployment that names no sandbox block, and not on
// one whose gVisor project names a microvm block no issue's pod runs in (what a canary reverted
// leaves in place).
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

// An issue put on a gVisor project's canary list runs in a microVM from then on, so its gVisor pod
// has drifted, and PodDrift names the sandbox alone, from none to the microVM the pod would be
// built in now: the round that reason opens has its workers push, then replaces the pod with a
// microVM one. The pod of an issue the list does not name still runs where its issue does, and has
// drifted from nothing.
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

// A project whose sandbox becomes microvm runs every issue's pod in a microVM from then on, so
// every gVisor issue pod it has running reads the sandbox as drifted, and nothing else.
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

// The switch from a canary to the whole project — type microvm and the canary list emptied in one
// change — leaves a canary's microVM pod where it is: its issue runs in a microVM before and after,
// under the same microvm block, so the pod reads nothing, and no round replaces the pod the canary
// proved. The gVisor pod of an issue the list never named moves with the project.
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

// An issue a microVM project puts on its canary list runs in gVisor from then on, so its microVM
// pod reads the sandbox as drifted, from the microVM it runs in to none, and the microVM pod of
// another issue of the project reads nothing.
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

// The microvm block's storage class is in a microVM pod's shape, as its disk's class, so a change
// of it drifts every microVM issue pod: the sandbox is drift that drains, so each such pod keeps
// working until its idle release and the issue's next pod is on the new class; the gVisor pods of
// the same project are on runtime.kubernetes.storage_class, which the block's does not touch, and
// read nothing. The block's metadata endpoint, its runtime class and its guest memory are the
// other settings a microVM pod alone is built from (the launcher's flags and its projected token,
// the pod's RuntimeClass, and its Kata annotation), and each drifts the same pods, which drain the
// same way, while the controller's pod is replaced at its next launch that installs nothing: a pod
// runs under one RuntimeClass and boots its guest with one memory for its whole life.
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

// keep_volume is in a microVM issue pod's shape, as where its disk comes from, so turning it on or
// off drifts every microVM issue pod, which drains, and the pod after its idle release is on the
// disk the setting now gives it. The gVisor pods of the same project read nothing: the setting
// keeps none of their volumes. The setting off is written nowhere, so a microVM pod's shape with it
// off carries no keep_volume key, as the release before the setting recorded, and the setting's
// arrival drifted no pod.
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

// The three facets a round's workers can be asked about — the operator's volume and mount holding a
// named role's overlays, the secrets broker's enrollment, and the session store — are read by
// PodDrift, and no observation of the pod names one any more: a role whose pod holds one keeps
// running until it has answered its round, where a StaleAddress naming it would have the
// supervisor repoint it mid-turn. A deployment that enrolls with the broker only now moves no
// address of the running generation either: that generation runs in a pod carrying no enrollment,
// so it was handed no AGENT_SECRETS_URL and is handed none now (Runtime.enrollsIn,
// movedEnvironment). Each role of such a pod is Alive until its round replaces the pod.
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

// A pod runs as the ServiceAccount it was created with for its whole life, so an operator's
// change of runtime.kubernetes.pod.service_account is drift of every issue pod created under the
// account before it, and PodDrift is what names it: the round that reason opens asks every worker
// in the pod to do the steps of its update message (supervise.UpdateTask), and only then replaces
// the pod (accountDrift). The reason carries both accounts, the one the pod runs as and the one
// configured now, each read through serviceAccountOr — so a pod already on the configured
// account has drifted from nothing, and so has one on `default` under a configuration naming no
// account, which is that same account spelled the other way, while a pod on a named account
// under a configuration naming none has drifted, with `default` read into the configured half of
// its reason. The account is the only thing each case changes, so it is the only reason PodDrift
// has to give: a pod drifted in the account alone is named for the account and for nothing else.
//
// The reason's kind is runtime.DriftAccount, which breaks the pod (R7 of #5285, spec v23: the
// spec's architect ruled at 04:00Z on 2026-11-24 that a pod's account is such a drift), so the
// round records it opening on runtime.BreakingDrift, and the daemon's update round over it replaces
// the pod after the read of its workspace, whatever the read finds, and tells the issue's architect
// what it took (runtime.Breaks).
func TestPodDriftNamesTheServiceAccountThePodRunsAs(t *testing.T) {
	t.Parallel()
	// The phrase drift.go's PodDrift builds, "account "+<the account the pod runs as>+", now "+<the
	// configured account>, of the kind runtime.DriftAccount, pinned whole and spelled out: it is what an
	// operator reads of the round, so a change of it there is read beside this test of what it
	// means. Its two halves here are defaultServiceAccount, which the rig's pods run as, and
	// otherAccount; the row that configures no account pins those two halves the other way round,
	// and reads `default` in the configured one, which is what serviceAccountOr makes of an unset
	// account.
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

// No round covers the project controller's pod (roundCovers), so its pod has drifted from nothing
// whatever the configuration says now — the ServiceAccount it runs as included: the controller
// holds no issue workspace and has nothing to push, so there is nobody in that pod to task and no
// round to open over it. What this answers nothing for, its next launch replaces instead: a launch
// that installs nothing for every kind of drift, as it always did, and a launch installing a
// stale-plugin pair for the image alone (podImageDrift)
// (TestALaunchReplacesAPodNoRoundCoversWhoseShapeHasDrifted,
// TestTheControllersPodIsNotLeftBehindByAConfigurationItCannotCarry, and for the account
// TestALaunchKeepsAnAccountDriftedPodARoundCoversAndReplacesOneNoRoundCovers): a pod neither
// covers would run on for ever against a configuration it cannot carry.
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

// PodRepository is the repository the pod's own workspace fetch clones, which is the repository
// its launch named: the one every role in that pod works, and the owner whose gh directories and
// token the pod holds, until the pod is replaced. The daemon reads it against the issue's record
// and replaces a pod the record has moved away from (internal/daemon's groupDrift), so what is
// read here is the pod's statement and nothing else.
//
// The controller's pod clones no repository and answers "", as does a claim that records no
// process: an unknown, which says nothing about what anything was built from.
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

// The pod the locator records not being there is said, and never read as a pod that has drifted
// from nothing: a Sandbox gone and a pod that is not the one the locator records each answer
// runtime.ErrPodGone, however far the configuration has moved. The daemon's round turns on the
// difference — a pod that drifted from nothing is still running, and the round open over it
// replaces it as it promised its workers it would, where a pod that is not there took whatever
// was unpushed on its disk with it, and the workers of its round must be told
// (internal/daemon's groupDrift).
//
// A claim running nowhere records no pod at all, so nothing of it is gone and nothing of it has
// drifted.
func TestPodDriftSaysThePodTheLocatorRecordsIsNotThere(t *testing.T) {
	t.Parallel()
	moved := func(o *Options) { o.Image = nextImage }

	g := newRig(t, nil)
	loc := g.spawn(workerSpec(t))
	r2 := secondRuntime(t, g, moved)()
	if drifted, err := r2.PodDrift(g.ctx, runtime.Known{Claim: workerToken}); err != nil || len(drifted) > 0 {
		t.Errorf("PodDrift of a claim running nowhere = %q, %v; want nothing", drifted, err)
	}

	// Another pod of the same Sandbox: the one the locator records is gone.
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

// The pod an issue's Sandbox holds now, asked by the issue alone (IssuePod), which is what the
// daemon decides an update round whose claims record no pod by. While the Sandbox's own pod is
// there it is that pod; once that pod goes it is the pod the controller made in its place, which
// is another uid; and once the Sandbox itself is gone it is no pod at all, though the store was
// read. An issue no Sandbox was ever made for reads the same as one whose Sandbox is gone.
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

// A pod under a suspended Sandbox is on its way out, and the round over it decides nothing true
// — unless the suspension is that round's own replacement. ReplacePod suspends the Sandbox and
// names the displaced pod on it under the round's own mark in one write (roundDisplacedAnnotation,
// displacing) and then waits the pod out, so between those two the Sandbox is suspended,
// names this very pod for the round, and the pod is still there: that is the round's own
// replacement in flight, and it reads as a pod that is there and has not drifted, which is what
// ends the round as the replacement it is. The same Sandbox suspended by anything else — an
// operator, a tree moved on, a launch replacing the pod — carries no such mark, or one naming
// another pod, and reads runtime.ErrPodGone. A launch's replacement names the pod it displaced
// too (displacedAnnotation), and is read as a pod gone all the same: it is taking the pod's disk
// with it, which is the end the round's workers must be told of.
//
// The configuration has moved here, so a pod answered for at all answers the moved image: an
// empty answer is this reading and nothing else.
func TestPodDriftReadsASuspendedSandboxAsItsOwnReplacementOrAsAGonePod(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	// The pod of a suspended Sandbox stays terminating, which is the window every reading below
	// is taken in: the suspension has landed and the pod has not ended.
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

	if _, err := g.r.suspendAnnotating(g.ctx, g.sandbox(name), displacing(types.UID(loc.Sandbox.PodUID), launchReplacement)); err != nil {
		t.Fatalf("name the locator's own pod as the one a launch replaced: %v", err)
	}
	suspended("a launch's replacement of the locator's own pod", func(s *sandbox) bool {
		_, forRound := s.Annotations[roundDisplacedAnnotation]
		return s.Annotations[displacedAnnotation] == loc.Sandbox.PodUID && !forRound
	})
	gone("a pod a launch's replacement suspended the sandbox over")

	if _, err := g.r.suspendAnnotating(g.ctx, g.sandbox(name), displacing("uid-pod-earlier", roundReplacement)); err != nil {
		t.Fatalf("name an earlier pod as the one the daemon replaced: %v", err)
	}
	suspended("it naming an earlier replaced pod", func(s *sandbox) bool {
		return s.Annotations[roundDisplacedAnnotation] == "uid-pod-earlier"
	})
	gone("a suspended sandbox naming another pod as the one its round replaced")

	if _, err := g.r.suspendAnnotating(g.ctx, g.sandbox(name), displacing(types.UID(loc.Sandbox.PodUID), roundReplacement)); err != nil {
		t.Fatalf("name the locator's own pod as the one this round replaced: %v", err)
	}
	suspended("it naming the locator's own pod for its round", func(s *sandbox) bool {
		return s.Annotations[roundDisplacedAnnotation] == loc.Sandbox.PodUID
	})
	if drifted := driftOf(t, g, r2, loc); len(drifted) > 0 {
		t.Errorf("PodDrift of this round's own replacement in flight = %q, want nothing: the pod is there and the round ends on it", drifted)
	}
}

// The two acts that replace a live pod leave the same Sandbox behind — suspended, naming that pod
// as the one the daemon displaced (displacedAnnotation), the pod still terminating — and a sweep
// that reads it between the suspension and the pod's end must tell them apart, because what it
// answers is what the round's workers are told. The round's own ReplacePod is a pod that is there
// and has not drifted, so the round ends as the replacement it is; a launch replacing the same pod
// is runtime.ErrPodGone, since that launch takes the pod's disk with whatever a worker has not
// pushed, and a round that ended as its own replacement would report nothing lost.
//
// Both are driven through the callers themselves, never by writing the annotations here: a future
// caller of displacing that forgets which kind of replacement it is making fails this.
// The launch is a Resume into a pod whose launcher dials the stream the daemon has left, the kind
// of drift no round answers — its workers cannot be reached to be asked anything — and so the one
// that makes a launch replace an issue pod where it stands (movedInPod). The operator's volume
// moved in both cases, which is drift a round does answer: a pod read for at all answers it, so
// the empty answer the round's own replacement reads as is that reading and nothing else.
func TestPodDriftTellsTheRoundsOwnReplacementFromALaunchs(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		moved   func(*Options)
		replace func(*rig, *Runtime, runtime.Locator, runtime.SpawnSpec) error
		gone    bool
	}{
		"the round's own replacement in flight": {
			moved: withOperatorVolume,
			replace: func(g *rig, r *Runtime, loc runtime.Locator, _ runtime.SpawnSpec) error {
				return r.ReplacePod(g.ctx, runtime.Known{Claim: loc.Claim, Locator: &loc}, stillDue)
			},
		},
		"a launch replacing the same pod": {
			moved: func(o *Options) { withOperatorVolume(o); moveStream(o) },
			replace: func(g *rig, r *Runtime, loc runtime.Locator, spec runtime.SpawnSpec) error {
				spec.Generation, spec.BootToken, spec.ResumeSessionFile = 2, "boot-g2", resumeSession
				_, err := r.Resume(g.ctx, &loc, spec)
				return err
			},
			gone: true,
		},
	} {
		t.Run(name, func(t *testing.T) {
			// Two bounds decide this row, and both were too near its own work. The replacement
			// runs in a goroutine while the row reads, and each of its waits (awaitPodGone, then
			// awaitNewPod) is bounded by BootTimeout, which the rig and testOptions both set to
			// two seconds: the row's reading has to finish inside that or the wait it must end
			// gives up first. Bounded by the test's own deadline instead, as suspendDelay below
			// already is, those waits end on their events and only a hang reaches the bound
			// (INFRA-985). Both runtimes get it: the replacement runs on the second one, which
			// builds its own Options.
			longBoot := func(o *Options) { o.BootTimeout = time.Minute }
			g := newRig(t, nil, withOptions(longBoot))
			// The pod stays terminating until this test ends it, which is the window the reading
			// is taken in: the suspension has landed and the pod has not ended.
			g.suspendDelay.Store(int64(time.Minute))
			spec := workerSpec(t)
			loc := g.spawn(spec)
			sandboxName := loc.Sandbox.Name
			r2 := secondRuntime(t, g, func(o *Options) {
				tc.moved(o)
				longBoot(o)
			})()
			g.connectRunning(spec.Claim, loc.Sandbox.Generation)
			g.eventually("the role's launcher to report its child to the restarted daemon", func() bool {
				state, connected := r2.launchers.state(spec.Claim, loc.Sandbox.PodUID)
				return connected && state.Child != nil
			})
			if drifted := driftOf(t, g, r2, loc); len(drifted) == 0 {
				t.Fatal("PodDrift of the running pod is empty, so this case proves nothing: the reading below could not be the drift that cleared")
			}

			replaced := make(chan error, 1)
			go func() { replaced <- tc.replace(g, r2, loc, spec) }()
			g.eventually("the replacement to suspend the sandbox naming this pod", func() bool {
				s, err := r2.storedSandbox(sandboxName)
				return err == nil && s != nil && s.mode() == modeSuspended && s.Annotations[displacedAnnotation] == loc.Sandbox.PodUID
			})
			if pod := g.pod(sandboxName); pod == nil || string(pod.UID) != loc.Sandbox.PodUID {
				t.Fatalf("the pod of %s went before the reading, so this case reads a pod that is gone rather than one on its way out", sandboxName)
			}
			drifted, err := r2.PodDrift(g.ctx, runtime.Known{Claim: loc.Claim, Locator: &loc})
			switch {
			case tc.gone && !errors.Is(err, runtime.ErrPodGone):
				t.Errorf("PodDrift of a pod a launch is replacing = %q, %v; want runtime.ErrPodGone: the launch takes its disk with whatever its workers have not pushed", drifted, err)
			case !tc.gone && (err != nil || len(drifted) > 0):
				t.Errorf("PodDrift of this round's own replacement in flight = %q, %v; want nothing and no error: the pod is there and the round ends on it", drifted, err)
			}

			// End the pod the replacement is waiting out, as the cluster does once it has
			// terminated, so the act under test finishes as it would there. The rig's own
			// controller ends it, by shortening the delay it holds a terminating pod for: a
			// delete the row made itself, behind that controller, is undone by the controller's
			// next write of the deletion timestamp, because the fake tracker's Update adds an
			// object it does not find rather than refusing. The pod came back microseconds after
			// the row deleted it, awaitPodGone's own read of the API then found it, and the
			// replacement waited the whole minute out (INFRA-985).
			g.suspendDelay.Store(0)
			g.eventually("the pod the replacement is waiting out to end", func() bool {
				return g.pod(sandboxName) == nil
			})
			if err := <-replaced; err != nil {
				t.Fatalf("the replacement: %v", err)
			}
		})
	}
}

// ReplacePod is what ends a pod whose update round is over: it names the pod on its Sandbox as the
// one the daemon replaced, and as the one this round replaced, suspends the Sandbox in that same
// write, and returns only once the cluster no longer has the pod. It creates nothing in its stead
// — the role that resumes next provisions a pod from the current configuration — and every role
// still running in the pod is reported ended by the daemon's own act, never dead.
func TestReplacePodNamesTheDisplacedPodAndWaitsItOut(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	tester, reviewer := workerSpec(t), testSpec(t, otherToken, claim.RoleReviewer, testTree)
	testerLoc, reviewerLoc := g.spawn(tester), g.spawn(reviewer)
	name := testerLoc.Sandbox.Name

	if err := g.r.ReplacePod(g.ctx, runtime.Known{Claim: workerToken, Locator: &testerLoc}, stillDue); err != nil {
		t.Fatalf("ReplacePod: %v", err)
	}
	if named := g.sandbox(name).Annotations[displacedAnnotation]; named != testerLoc.Sandbox.PodUID {
		t.Fatalf("the Sandbox names %q as the pod the daemon replaced, want %s", named, testerLoc.Sandbox.PodUID)
	}
	if named := g.sandbox(name).Annotations[roundDisplacedAnnotation]; named != testerLoc.Sandbox.PodUID {
		t.Fatalf("the Sandbox names %q as the pod this round replaced, want %s: it is the mark that tells this replacement from a launch's (PodDrift)",
			named, testerLoc.Sandbox.PodUID)
	}
	if mode := g.sandbox(name).mode(); mode != modeSuspended {
		t.Fatalf("the Sandbox is %s after its pod was replaced, want it suspended", mode)
	}
	if pod := g.pod(name); pod != nil && string(pod.UID) == testerLoc.Sandbox.PodUID {
		t.Fatalf("ReplacePod returned with pod %s still in the cluster", pod.UID)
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

	// Nothing was created in its stead: the next launch provisions the new pod.
	tester.Generation, tester.BootToken, tester.ResumeSessionFile = 2, "boot-tester-g2", resumeSession
	resumed, err := g.r.Resume(g.ctx, &testerLoc, tester)
	if err != nil {
		t.Fatalf("Resume after the replacement: %v", err)
	}
	if resumed.Sandbox.PodUID == testerLoc.Sandbox.PodUID {
		t.Fatalf("the tester resumed into the replaced pod %s", testerLoc.Sandbox.PodUID)
	}
}

// The pod the replacement's next launch provisions runs as the account the configuration names
// now, and has drifted from nothing: that is the whole of moving the account to the round. An
// operator changes runtime.kubernetes.pod.service_account, each issue pod's own round names the
// account among its reasons (PodDrift, accountDrift), the round replaces the pod once its workers
// have pushed, and the role that resumes next comes up in a pod holding the new identity, with
// nothing of the old account left for a launch to replace.
func TestTheLaunchAfterAReplacementProvisionsAPodOnTheConfiguredAccount(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	loc := g.spawn(workerSpec(t))
	r2 := restartedOver(t, g, loc, func(o *Options) { o.Pod.ServiceAccount = otherAccount })
	if drifted := driftOf(t, g, r2, loc); len(drifted) == 0 {
		t.Fatalf("PodDrift of a pod on another account = %q, want the account among its reasons: this is the round that reason opens", drifted)
	}

	if err := r2.ReplacePod(g.ctx, runtime.Known{Claim: workerToken, Locator: &loc}, stillDue); err != nil {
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

// The caller's last word is taken under the pod's launch turn and one statement before the
// suspension: the Sandbox is still as the caller left it when due is asked, and a due that
// refuses leaves the pod running and the Sandbox unwritten, with its own error handed back. That
// ordering is the whole point of asking here — the launch turn is where this call waits minutes,
// and a round that completed before the wait is a round a worker can start a turn in during it.
func TestReplacePodAsksWhetherItIsStillDueBeforeItSuspends(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	loc := g.spawn(workerSpec(t))
	name := loc.Sandbox.Name
	known := runtime.Known{Claim: workerToken, Locator: &loc}

	refused := errors.New("a worker of the round started a turn")
	asked := 0
	if err := g.r.ReplacePod(g.ctx, known, func(context.Context) error {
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

	// A due that answers nil replaces the pod as every other caller's does.
	if err := g.r.ReplacePod(g.ctx, known, func(context.Context) error { return nil }); err != nil {
		t.Fatalf("ReplacePod of a replacement still due: %v", err)
	}
	if mode := g.sandbox(name).mode(); mode != modeSuspended {
		t.Fatalf("the Sandbox is %s after a replacement that was still due, want it suspended", mode)
	}
}

// ReplacePod has nothing to end for a claim that runs nowhere, for a Sandbox that is absent or
// already suspended, or for a locator whose pod is no longer the Sandbox's own: each answers nil
// having written nothing, so a round whose pod went on its own finishes rather than failing.
func TestReplacePodIsANoOpWithoutThePodTheLocatorRecords(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	loc := g.spawn(workerSpec(t))
	name := loc.Sandbox.Name
	if err := g.r.ReplacePod(g.ctx, runtime.Known{Claim: workerToken}, stillDue); err != nil {
		t.Fatalf("ReplacePod of a claim running nowhere: %v", err)
	}

	suspendSandbox(t, g, g.r, name)
	g.clearActions()
	if err := g.r.ReplacePod(g.ctx, runtime.Known{Claim: workerToken, Locator: &loc}, stillDue); err != nil {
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
	if err := gone.r.ReplacePod(gone.ctx, runtime.Known{Claim: workerToken, Locator: &goneLoc}, stillDue); err != nil {
		t.Fatalf("ReplacePod of an absent sandbox: %v", err)
	}
}

// ReplaceIssuePod is ReplacePod for an update round whose claims record no process in its pod
// (dispatch://INFRA-4109 R7): the daemon names the pod by the issue and the round's own pod uid,
// since no locator is left to name it by. Where there is no pod of that round to end — no Sandbox
// of the issue, a Sandbox whose pod is not the round's, a Sandbox already suspended — it answers
// nil, asks nothing and writes nothing. Where there is, it asks the caller's last word under the
// pod's launch turn, and a refusal hands back its own error having written nothing, so a launch
// that holds the turn is never cut. A replacement made is the round's own, as ReplacePod's is: the
// Sandbox is suspended under the round's displaced-pod mark, which is what a sweep reading it
// before the pod ends tells this replacement from a launch's by (PodDrift), and the call returns
// once the pod is gone, with the issue's Sandbox holding no pod.
func TestReplaceIssuePodEndsTheRoundsPodUnderItsLaunchTurn(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	asked := 0
	notAsked := func(context.Context) error {
		asked++
		return errors.New("a replacement with no pod of its round to end asked whether it was due")
	}
	if err := g.r.ReplaceIssuePod(g.ctx, "LEGION-999", "uid-pod-of-no-sandbox", notAsked); err != nil {
		t.Fatalf("ReplaceIssuePod of an issue with no Sandbox: %v", err)
	}

	loc := g.spawn(workerSpec(t))
	name, pod := loc.Sandbox.Name, loc.Sandbox.PodUID
	g.clearActions()
	if err := g.r.ReplaceIssuePod(g.ctx, testTree, "uid-pod-of-another-round", notAsked); err != nil {
		t.Fatalf("ReplaceIssuePod of a pod the Sandbox does not hold: %v", err)
	}
	if wrote := g.writes(); len(wrote) > 0 {
		t.Fatalf("ReplaceIssuePod of a pod the Sandbox does not hold wrote %v", wrote)
	}

	refused := errors.New("a launch into the pod is in a decision")
	turnHeld := false
	if err := g.r.ReplaceIssuePod(g.ctx, testTree, pod, func(ctx context.Context) error {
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

	if err := g.r.ReplaceIssuePod(g.ctx, testTree, pod, stillDue); err != nil {
		t.Fatalf("ReplaceIssuePod of a replacement still due: %v", err)
	}
	s := g.sandbox(name)
	if s.mode() != modeSuspended || s.Annotations[displacedAnnotation] != pod || s.Annotations[roundDisplacedAnnotation] != pod {
		t.Fatalf("the Sandbox after the replacement is %s naming %q displaced and %q replaced by its round, want it suspended naming %s for both",
			s.mode(), s.Annotations[displacedAnnotation], s.Annotations[roundDisplacedAnnotation], pod)
	}
	if p := g.pod(name); p != nil && string(p.UID) == pod {
		t.Fatalf("ReplaceIssuePod returned with pod %s still in the cluster", pod)
	}
	if held, read := g.r.IssuePod(testTree); !read || held != "" {
		t.Fatalf("IssuePod of %s after the replacement = %q, read %t; want no pod, read", testTree, held, read)
	}

	g.clearActions()
	if err := g.r.ReplaceIssuePod(g.ctx, testTree, pod, notAsked); err != nil {
		t.Fatalf("ReplaceIssuePod of a suspended Sandbox: %v", err)
	}
	if wrote := g.writes(); len(wrote) > 0 {
		t.Fatalf("ReplaceIssuePod of a suspended Sandbox wrote %v", wrote)
	}
	if asked != 0 {
		t.Fatalf("a replacement with no pod of its round to end asked whether it was due %d times, want never", asked)
	}
}

// The runtime answers neither question about a locator it did not mint: a tmux pane's, or one
// naming another namespace or another claim's Sandbox, is refused rather than acted on.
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
	if err := g.r.ReplacePod(g.ctx, known, stillDue); err == nil {
		t.Error("ReplacePod of a locator in another namespace acted")
	}
}

// stillDue is the last word a test gives ReplacePod when its own subject is not that word: the
// replacement is due, so the runtime goes on. The parameter is required, since a replacement is
// the one call that deletes an issue's disk and every caller states what makes it still due.
func stillDue(context.Context) error { return nil }

// slotsDriftOf is why the pod podUID of issue has drifted from the slots its plan names
// (PodSlotsDrift), each reason's phrase. A plan that cannot be read fails the test, and so does a
// reason of another kind than runtime.DriftRoles: the agent of a slot the pod lacks cannot start in
// it, so a slot drift drains and opens a round at once (runtime.DriftRoles is Drains and StartWaits).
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

// A live pod built for a plan whose agents are all roles drifts on its slots once a later version
// of the plan names an agent no role has, `implementer-2` here, so the update round opens over it and
// the start of that agent, which waits for a pod with its slot, is not left to wait for ever. A pod
// that holds a slot the plan no longer names does not drift for it: it runs every agent there is.
// The drift binds to the pod the round reads: asked of another uid than the live pod's, it answers
// nothing, so a replacement between the round's read and this one carries no gone pod's slots onto
// the new one.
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

	// A pod built with two agents no role has keeps both slots; a later plan that drops one but
	// still names the other, which the pod holds, does not drift: the pod runs every agent the plan
	// names. (A rule that compared the pod's slots with the plan's as equal sets would drift on the
	// dropped one, so the later plan keeps a slot the pod holds for this case to catch it.)
	held := newRig(t, nil, withPlanAgents(map[claim.Agent]claim.Role{"implementer-2": claim.RoleImplementer, "implementer-3": claim.RoleImplementer}))
	kept := held.spawn(testSpec(t, deploymentImplementer, claim.RoleImplementer, testTree))
	held.store.plan(testTree, map[claim.Agent]claim.Role{"implementer-3": claim.RoleImplementer})
	if drifted := slotsDriftOf(t, held.ctx, held.r, testTree, kept.Sandbox.PodUID); len(drifted) > 0 {
		t.Errorf("PodSlotsDrift of a pod holding a slot its plan no longer names, its plan still naming another the pod holds = %q, want nothing", drifted)
	}
}

// A pod under a suspended Sandbox drifts on no slot its issue's plan names, as it drifts on no other
// reason (PodDrift): the drift reads the live pod (livePod), which a suspended Sandbox has none of —
// the round's own replacement in flight, whose next launch builds the pod again from the plan in
// force, or a pod gone — so the plan is not read at all. The fault: the slot of a plan's agent that
// the ending pod lacks came back as a reason, and a sweep with no round open could open a new round
// over a pod being deleted.
func TestAPodUnderASuspendedSandboxDoesNotDriftOnItsSlots(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withPlanAgents(map[claim.Agent]claim.Role{"implementer": claim.RoleImplementer, "reviewer": claim.RoleReviewer}))
	// The pod of a suspended Sandbox stays terminating, which is the window the reading below is
	// taken in: the suspension has landed and the pod has not ended.
	g.suspendDelay.Store(int64(time.Minute))
	loc := g.spawn(testSpec(t, deploymentImplementer, claim.RoleImplementer, testTree))
	name := loc.Sandbox.Name
	g.store.plan(testTree, map[claim.Agent]claim.Role{
		"implementer": claim.RoleImplementer, "reviewer": claim.RoleReviewer, "implementer-2": claim.RoleImplementer,
	})
	if drifted := slotsDriftOf(t, g.ctx, g.r, testTree, loc.Sandbox.PodUID); len(drifted) == 0 {
		t.Fatal("PodSlotsDrift of the running pod, its plan naming implementer-2, is empty, so this case proves nothing: nothing below could be read as the drift that cleared")
	}

	if _, err := g.r.suspendAnnotating(g.ctx, g.sandbox(name), displacing(types.UID(loc.Sandbox.PodUID), roundReplacement)); err != nil {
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

// PodSlotsDrift returns the error of a Sandbox it cannot decode (livePodOf over storedSandbox),
// so the daemon's sweep reads the pod as unread rather than as no drift, which could end an open
// plan-slot round or fail to open one. The control is livePodOf swallowing that error and
// answering no pod, so PodSlotsDrift answers no drift and no error.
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
