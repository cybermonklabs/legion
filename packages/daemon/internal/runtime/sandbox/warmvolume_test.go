package sandbox

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// warmSnapshotObject is a VolumeSnapshot of the runtime's namespace as the snapshot controller
// leaves one: labelled for repository (value), created at created, and, where restore is not "",
// with that restore size and ready as ready says.
func warmSnapshotObject(name, value string, created time.Time, ready bool, restore string) *unstructured.Unstructured {
	snapshot := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": volumeSnapshotGVR.GroupVersion().String(),
		"kind":       volumeSnapshotKind,
		"metadata": map[string]any{
			"name": name, "namespace": testNamespace, "labels": map[string]any{labelWarmRepository: value},
		},
		"spec":   map[string]any{"source": map[string]any{"persistentVolumeClaimName": name}},
		"status": map[string]any{"readyToUse": ready},
	}}
	snapshot.SetCreationTimestamp(metav1.NewTime(created))
	if restore != "" {
		_ = unstructured.SetNestedField(snapshot.Object, restore, "status", "restoreSize")
	}
	return snapshot
}

// snapshotDynamic is a dynamic fake that serves VolumeSnapshots, holding snapshots.
func snapshotDynamic(t *testing.T, snapshots ...*unstructured.Unstructured) *dynamicfake.FakeDynamicClient {
	t.Helper()
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(k8sruntime.NewScheme(), map[schema.GroupVersionResource]string{
		volumeSnapshotGVR: "VolumeSnapshotList",
	})
	for _, snapshot := range snapshots {
		if err := dyn.Tracker().Create(volumeSnapshotGVR, snapshot, snapshot.GetNamespace()); err != nil {
			t.Fatal(err)
		}
	}
	return dyn
}

// warmRuntime is the golden runtime with warm_volumes as on says, reading VolumeSnapshots from dyn.
func warmRuntime(t *testing.T, on bool, dyn *dynamicfake.FakeDynamicClient, edits ...func(*Options)) *Runtime {
	t.Helper()
	r := sandboxRuntime(t, SandboxConfig{Type: SandboxGVisor}, append([]func(*Options){func(o *Options) { o.WarmVolumes = on }}, edits...)...)
	r.dyn = dyn
	return r
}

// The disk of the launch's pod, as its template names it, and its claim's data source, nil for none.
func warmDataSource(t *testing.T, r *Runtime, l launch) *corev1.TypedObjectReference {
	t.Helper()
	return podDisk(t, r.podTemplate(l).Spec).Spec.DataSourceRef
}

// Under warm_volumes a new issue pod's volume is made from the newest VolumeSnapshot of its own
// repository that is ready and fits the issue volume (20Gi in the golden options): an older ready
// one, a newer one not ready, one too large, one whose restore size is absent, one being deleted
// and another repository's newest are each passed over, and the pod's claim names the one chosen
// as its data source. With none that qualifies the claim names none.
func TestAWarmSnapshotMakesANewIssuePodsVolume(t *testing.T) {
	t.Parallel()
	spec := rootSpec(t)
	value, err := warmRepositoryLabelValue(spec.Repository)
	if err != nil {
		t.Fatal(err)
	}
	if value != "sjawhar.legion-smoke" {
		t.Fatalf("the warm label value of %s is %q, want sjawhar.legion-smoke", spec.Repository, value)
	}
	other, err := warmRepositoryLabelValue(ghrepo.MustParse("sjawhar/other"))
	if err != nil {
		t.Fatal(err)
	}
	base := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	at := func(minutes int) time.Time { return base.Add(time.Duration(minutes) * time.Minute) }
	deleting := warmSnapshotObject("deleting", value, at(9), true, "20Gi")
	deleting.SetDeletionTimestamp(new(metav1.NewTime(at(10))))
	for _, tc := range []struct {
		name      string
		snapshots []*unstructured.Unstructured
		want      string
	}{
		{"the newest ready one that fits", []*unstructured.Unstructured{
			warmSnapshotObject("older", value, at(1), true, "20Gi"),
			warmSnapshotObject("chosen", value, at(2), true, "19Gi"),
			warmSnapshotObject("not-ready", value, at(3), false, "20Gi"),
			warmSnapshotObject("too-large", value, at(4), true, "21Gi"),
			warmSnapshotObject("no-restore-size", value, at(5), true, ""),
			warmSnapshotObject("another-repository", other, at(6), true, "20Gi"),
			deleting,
		}, "chosen"},
		{"by name between two of one moment", []*unstructured.Unstructured{
			warmSnapshotObject("a", value, at(1), true, "20Gi"),
			warmSnapshotObject("b", value, at(1), true, "20Gi"),
		}, "b"},
		{"none ready", []*unstructured.Unstructured{
			warmSnapshotObject("not-ready", value, at(3), false, "20Gi"),
		}, ""},
		{"another repository's alone", []*unstructured.Unstructured{
			warmSnapshotObject("another-repository", other, at(6), true, "20Gi"),
		}, ""},
		{"none at all", nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := warmRuntime(t, true, snapshotDynamic(t, tc.snapshots...))
			l := launchOf(t, r, spec)
			l.warmSnapshot = r.warmVolumeSource(context.Background(), l)
			if l.warmSnapshot != tc.want {
				t.Fatalf("the warm source is %q, want %q", l.warmSnapshot, tc.want)
			}
			source := warmDataSource(t, r, l)
			if tc.want == "" {
				if source != nil {
					t.Fatalf("the issue claim's data source is %+v, want none", source)
				}
				return
			}
			want := &corev1.TypedObjectReference{APIGroup: new("snapshot.storage.k8s.io"), Kind: "VolumeSnapshot", Name: tc.want}
			if !reflect.DeepEqual(source, want) {
				t.Fatalf("the issue claim's data source is %+v, want %+v", source, want)
			}
			// The pinned Sandbox CRD declares the field, so the API server keeps it in the template.
			s := r.sandboxManifest(l)
			s.Spec.PodTemplate, s.Spec.OperatingMode = r.podTemplate(l), modeRunning
			encoded, err := encodeSandbox(s)
			if err != nil {
				t.Fatal(err)
			}
			if found := schemaViolations(wire(t, encoded.Object), sandboxSchema(t), ""); len(found) > 0 {
				t.Fatalf("the manifest has fields the CRD does not declare as sent:\n%s", strings.Join(found, "\n"))
			}
		})
	}
}

// With warm_volumes off, the runtime reads no VolumeSnapshot, and the pod's template is the one a
// launch with no warm source builds, byte for byte, though a ready snapshot of the repository is
// there; so are the controller's pod and a microVM pod that keeps its volume with the key on.
func TestNoWarmSourceWithTheKeyOffForTheControllerOrAKeptVolume(t *testing.T) {
	t.Parallel()
	spec := rootSpec(t)
	value, err := warmRepositoryLabelValue(spec.Repository)
	if err != nil {
		t.Fatal(err)
	}
	// Each case holds a ready snapshot of the repository that fits.
	kept := func(o *Options) { o.Sandbox = SandboxConfig{Type: SandboxMicroVM, MicroVM: keptMicroVM()} }
	for name, build := range map[string]func(*testing.T, *dynamicfake.FakeDynamicClient) (*Runtime, launch){
		"the key off": func(t *testing.T, dyn *dynamicfake.FakeDynamicClient) (*Runtime, launch) {
			r := warmRuntime(t, false, dyn)
			return r, launchOf(t, r, spec)
		},
		"the controller's pod": func(t *testing.T, dyn *dynamicfake.FakeDynamicClient) (*Runtime, launch) {
			r := warmRuntime(t, true, dyn)
			return r, launchOf(t, r, controllerSpec(t))
		},
		"a kept volume": func(t *testing.T, dyn *dynamicfake.FakeDynamicClient) (*Runtime, launch) {
			r := warmRuntime(t, true, dyn, kept)
			l := launchOf(t, r, spec)
			if !l.keepsVolume() {
				t.Fatal("the microVM launch keeps no volume")
			}
			return r, l
		},
	} {
		t.Run(name, func(t *testing.T) {
			dyn := snapshotDynamic(t, warmSnapshotObject("ready", value, time.Now(), true, "20Gi"))
			r, l := build(t, dyn)
			before := r.podTemplate(l)
			l.warmSnapshot = r.warmVolumeSource(context.Background(), l)
			if l.warmSnapshot != "" {
				t.Fatalf("the warm source is %q, want none", l.warmSnapshot)
			}
			if reads := len(dyn.Actions()); reads != 0 {
				t.Errorf("the runtime made %d requests of the snapshot API, want none: %v", reads, dyn.Actions())
			}
			if after := r.podTemplate(l); !reflect.DeepEqual(after, before) {
				t.Errorf("the template of the provisioned launch is\n%+v\nwant the one of no warm source\n%+v", after, before)
			}
			if disk := podDiskSource(t, before.Spec); disk.Ephemeral != nil && disk.Ephemeral.VolumeClaimTemplate.Spec.DataSourceRef != nil {
				t.Errorf("the issue claim's data source is %+v, want none", disk.Ephemeral.VolumeClaimTemplate.Spec.DataSourceRef)
			}
		})
	}
}

// A list of VolumeSnapshots that fails — the CRD not installed, or a daemon whose ServiceAccount may
// not list them — starts the pod on an empty volume rather than failing its launch.
func TestAFailedSnapshotReadStartsTheVolumeEmpty(t *testing.T) {
	t.Parallel()
	dyn := snapshotDynamic(t)
	dyn.PrependReactor("list", "volumesnapshots", func(k8stesting.Action) (bool, k8sruntime.Object, error) {
		return true, nil, errors.New(`volumesnapshots.snapshot.storage.k8s.io is forbidden: User "system:serviceaccount:legion:legion-daemon" cannot list resource "volumesnapshots"`)
	})
	r := warmRuntime(t, true, dyn)
	l := launchOf(t, r, rootSpec(t))
	if got := r.warmVolumeSource(context.Background(), l); got != "" {
		t.Fatalf("the warm source is %q, want none", got)
	}
	if lists := len(dyn.Actions()); lists != 1 {
		t.Fatalf("the runtime made %d requests of the snapshot API, want the one list: %v", lists, dyn.Actions())
	}
}

// The warm label value is `<owner>.<name>` as the repository is recorded, and a repository whose
// value no label may carry — past 63 characters, or ending in `.`, `_` or `-` — has none.
func TestTheWarmLabelValueIsTheRecordedRepository(t *testing.T) {
	t.Parallel()
	for repository, want := range map[string]string{
		"rust-lang/crates.io-index":       "rust-lang.crates.io-index",
		"Acme/Widgets":                    "Acme.Widgets",
		"acme/.github":                    "acme..github",
		"acme/widgets_":                   "",
		"acme/widgets.":                   "",
		"acme/" + strings.Repeat("w", 60): "",
	} {
		got, err := warmRepositoryLabelValue(ghrepo.MustParse(repository))
		if want == "" {
			if err == nil {
				t.Errorf("%s has the warm label value %q, want a refusal", repository, got)
			}
			continue
		}
		if err != nil || got != want {
			t.Errorf("%s has the warm label value %q (%v), want %q", repository, got, err, want)
		}
	}
}

// A warm fill provisions with the issue pod's own workspace-init: its one init container is the
// one an issue pod of the repository runs — image, environment, mounts, reservation and security
// context — for the warm issue (workspace.WarmIssue) rather than the issue's, on a claim of the
// issue volume's class and size mounted where an issue pod mounts its disk; its Secret holds the
// provisioning data and is the one the init container mounts; and its snapshot is of that claim,
// labelled for the repository, on the named class.
func TestAWarmFillRunsTheIssuePodsWorkspaceInit(t *testing.T) {
	t.Parallel()
	r := warmRuntime(t, true, snapshotDynamic(t))
	spec := rootSpec(t)
	issue := launchOf(t, r, spec)
	data := map[string][]byte{provisionTokenKey: []byte("ghs_provision"), cacheTokenKey: []byte("bearer")}
	fill, err := r.warmFill("legion-legion-warm-sjawhar-legion-smoke-1766059200", spec.Repository, spec.DefaultBranch, "csi-hostpath-snapclass", data)
	if err != nil {
		t.Fatal(err)
	}
	name := fill.Pod.Name
	want := containerNamed(t, r.podTemplate(issue).Spec, initContainer)
	index := slices.Index(want.Command, "--issue")
	want.Command[index+1] = workspace.WarmIssue
	if len(fill.Pod.Spec.InitContainers) != 1 || !reflect.DeepEqual(fill.Pod.Spec.InitContainers[0], want) {
		t.Fatalf("the fill's init containers are %+v, want the issue pod's workspace-init for %s alone: %+v", fill.Pod.Spec.InitContainers, workspace.WarmIssue, want)
	}
	if fill.Pod.Spec.RestartPolicy != corev1.RestartPolicyNever || len(fill.Pod.Spec.Containers) != 1 {
		t.Errorf("the fill pod restarts %q and runs %d containers, want Never and one", fill.Pod.Spec.RestartPolicy, len(fill.Pod.Spec.Containers))
	}
	if got, want := liveRuntimeClass(fill.Pod.Spec), gvisor; got != want {
		t.Errorf("the fill pod runs under %q, want %q", got, want)
	}
	volumes := map[string]corev1.VolumeSource{}
	for _, volume := range fill.Pod.Spec.Volumes {
		volumes[volume.Name] = volume.VolumeSource
	}
	if disk := volumes[issueVolume].PersistentVolumeClaim; disk == nil || disk.ClaimName != fill.Claim.Name {
		t.Errorf("the fill pod's %s volume is %+v, want the claim %s", issueVolume, volumes[issueVolume], fill.Claim.Name)
	}
	if secret := volumes[provisionVolume].Secret; secret == nil || secret.SecretName != fill.Secret.Name {
		t.Errorf("the fill pod's %s volume is %+v, want the Secret %s", provisionVolume, volumes[provisionVolume], fill.Secret.Name)
	}
	if !reflect.DeepEqual(fill.Secret.Data, data) {
		t.Errorf("the fill's Secret holds %v, want %v", fill.Secret.Data, data)
	}
	if !reflect.DeepEqual(fill.Claim.Spec, r.diskSpec(issue)) {
		t.Errorf("the fill's claim is %+v, want the issue volume's %+v", fill.Claim.Spec, r.diskSpec(issue))
	}
	for kind, labels := range map[string]map[string]string{
		"claim": fill.Claim.Labels, "Secret": fill.Secret.Labels, "pod": fill.Pod.Labels, "snapshot": fill.Snapshot.GetLabels(),
	} {
		if want := map[string]string{labelWarmRepository: "sjawhar.legion-smoke"}; !reflect.DeepEqual(labels, want) {
			t.Errorf("the fill's %s carries %v, want %v", kind, labels, want)
		}
	}
	source, _, _ := unstructured.NestedString(fill.Snapshot.Object, "spec", "source", "persistentVolumeClaimName")
	class, _, _ := unstructured.NestedString(fill.Snapshot.Object, "spec", "volumeSnapshotClassName")
	if fill.Snapshot.GetName() != name || source != fill.Claim.Name || class != "csi-hostpath-snapclass" || fill.Snapshot.GetNamespace() != testNamespace {
		t.Errorf("the fill's snapshot is %v, want %s/%s of the claim %s on csi-hostpath-snapclass", fill.Snapshot.Object, testNamespace, name, fill.Claim.Name)
	}
	// The newest of the fill's snapshots, once ready, is what the next launch's volume is made from.
	ready := fill.Snapshot.DeepCopy()
	_ = unstructured.SetNestedField(ready.Object, true, "status", "readyToUse")
	_ = unstructured.SetNestedField(ready.Object, "20Gi", "status", "restoreSize")
	r.dyn = snapshotDynamic(t, ready)
	if got := r.warmVolumeSource(context.Background(), issue); got != name {
		t.Errorf("the next launch's warm source is %q, want the fill's snapshot %s", got, name)
	}
}

func liveRuntimeClass(pod corev1.PodSpec) string {
	if pod.RuntimeClassName == nil {
		return ""
	}
	return *pod.RuntimeClassName
}
