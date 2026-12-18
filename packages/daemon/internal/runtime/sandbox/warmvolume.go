package sandbox

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/validation"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// A warm volume is an issue pod's ephemeral volume made from a snapshot rather than empty, under
// runtime.kubernetes.warm_volumes (Options.WarmVolumes). A warm fill (NewWarmFill) provisions the
// repository's warm workspace (workspace.WarmIssue: the clone, its jj store and every file of the
// default branch) on a claim of the issue volume's class and size, with the issue pod's own
// workspace-init; a VolumeSnapshot of that claim, labelled labelWarmRepository, is what a new
// issue pod's volume is then made from (issuePod.disk), and its workspace-init adopts the warm
// workspace, fetching only the delta and writing only the files that differ
// (workspace.adoptWarmWorkspace). With no ready snapshot that fits, the volume starts empty and
// workspace-init provisions as it always did.

// labelWarmRepository marks a warm fill's objects — its claim, Secret, pod and the VolumeSnapshot
// of its volume — with the repository whose warm workspace the volume holds, `<owner>.<name>` as
// the repository is recorded (warmRepositoryLabelValue): the warm workspace's place on the volume
// is that repository's (workspace.Location), so a snapshot of another spelling would hold no warm
// workspace the issue's workspace-init finds.
const labelWarmRepository = "legion.dev/warm-repository"

// volumeSnapshotGVR is the CSI snapshot API's VolumeSnapshot, read as unstructured as the runtime
// reads its Sandboxes: the runtime links no client of the snapshot API. volumeSnapshotKind is the
// kind an issue volume's data source names.
var volumeSnapshotGVR = schema.GroupVersionResource{Group: "snapshot.storage.k8s.io", Version: "v1", Resource: "volumesnapshots"}

const volumeSnapshotKind = "VolumeSnapshot"

// warmRepositoryLabelValue is repository's labelWarmRepository value, `<owner>.<name>`, refused
// where it is no label value: past 63 characters, or with a name that ends in `.`, `_` or `-`.
func warmRepositoryLabelValue(repository ghrepo.Repository) (string, error) {
	value := repository.Owner() + "." + repository.Name()
	if problems := validation.IsValidLabelValue(value); len(problems) > 0 {
		return "", fmt.Errorf("the repository %s has no warm snapshot label: %s is no label value (%s)", repository, value, strings.Join(problems, "; "))
	}
	return value, nil
}

// warmVolumeSource is the VolumeSnapshot the new pod of launch l's ephemeral volume is made from
// (issuePod.disk), "" for a volume that starts empty: always where warm_volumes is off, for the
// controller's pod, and for a launch that keeps its volume, whose claim outlives its pods and is
// never made again. Otherwise it is the newest ready snapshot of l's repository that fits the issue
// volume (warmSnapshot). A read that fails is logged and answers "": the pod then starts on an
// empty volume, as it would with no snapshot, rather than the launch failing on what only speeds
// it.
func (r *Runtime) warmVolumeSource(ctx context.Context, l launch) string {
	if _, issue := l.kind.(issuePod); !issue || !r.warmVolumes || l.keepsVolume() {
		return ""
	}
	name, err := r.warmSnapshot(ctx, l.spec.Repository)
	if err != nil {
		r.log.Warn("sandbox runtime: no warm snapshot read; the issue pod's volume starts empty", "issue", l.spec.Issue, "repository", l.spec.Repository.String(), "error", err)
		return ""
	}
	if name != "" {
		r.log.Info("sandbox runtime: the issue pod's volume is made from the warm snapshot", "issue", l.spec.Issue, "repository", l.spec.Repository.String(), "snapshot", name)
	}
	return name
}

// warmSnapshot is the name of the newest VolumeSnapshot of the runtime's namespace that carries
// repository's labelWarmRepository, is ready to use and whose restore size is at most the issue
// volume's (newestWarmSnapshot); "" for none.
func (r *Runtime) warmSnapshot(ctx context.Context, repository ghrepo.Repository) (string, error) {
	value, err := warmRepositoryLabelValue(repository)
	if err != nil {
		return "", err
	}
	reading, cancel := call(ctx)
	defer cancel()
	list, err := r.dyn.Resource(volumeSnapshotGVR).Namespace(r.namespace).List(reading, metav1.ListOptions{LabelSelector: labelWarmRepository + "=" + value})
	if err != nil {
		return "", fmt.Errorf("list the VolumeSnapshots of %s: %w", repository, err)
	}
	return newestWarmSnapshot(list.Items, value, r.volumeSize), nil
}

// newestWarmSnapshot is the name of the newest of snapshots, by creation time and then by name,
// that carries the warm label value, is not being deleted, reads `status.readyToUse: true`, and
// whose `status.restoreSize` parses and is at most size: a volume of the issue's size can be made
// from it. A snapshot whose restore size is absent is passed over, since nothing then says the
// volume holds it.
func newestWarmSnapshot(snapshots []unstructured.Unstructured, value string, size resource.Quantity) string {
	var newest *unstructured.Unstructured
	for i := range snapshots {
		snapshot := &snapshots[i]
		if snapshot.GetLabels()[labelWarmRepository] != value || snapshot.GetDeletionTimestamp() != nil {
			continue
		}
		if ready, _, _ := unstructured.NestedBool(snapshot.Object, "status", "readyToUse"); !ready {
			continue
		}
		restore, found, _ := unstructured.NestedString(snapshot.Object, "status", "restoreSize")
		if !found {
			continue
		}
		restoreSize, err := resource.ParseQuantity(restore)
		if err != nil || restoreSize.Cmp(size) > 0 {
			continue
		}
		if newest == nil || newerSnapshot(snapshot, newest) {
			newest = snapshot
		}
	}
	if newest == nil {
		return ""
	}
	return newest.GetName()
}

func newerSnapshot(a, b *unstructured.Unstructured) bool {
	at, bt := a.GetCreationTimestamp(), b.GetCreationTimestamp()
	if !at.Equal(&bt) {
		return bt.Before(&at)
	}
	return a.GetName() > b.GetName()
}

// WarmFill is one warm fill of a repository's volume, the objects that make a warm snapshot, each
// in the runtime's namespace and carrying labelWarmRepository: Claim, a claim of the issue
// volume's class and size; Secret, the provisioning Secret an issue pod's would hold; Pod, whose
// one init container is an issue pod's workspace-init (issuePod.initContainers) on Claim, run for
// workspace.WarmIssue, and whose one container ends at once; and Snapshot, the VolumeSnapshot of
// Claim that new issue pods' volumes are made from once it is ready (warmVolumeSource). Whoever
// makes the snapshot creates Claim, Secret and Pod, waits for Pod to succeed, deletes Pod and
// Secret, creates Snapshot, waits for it to be ready, and deletes Claim.
type WarmFill struct {
	Claim    corev1.PersistentVolumeClaim
	Secret   corev1.Secret
	Pod      corev1.Pod
	Snapshot *unstructured.Unstructured
}

// warmFillContainer is a warm fill pod's one container, which only ends the pod once its init
// container has filled the volume.
const warmFillContainer = "done"

// NewWarmFill is the warm fill of repository, whose default branch is defaultBranch, at this
// moment: its provisioning Secret's data is an issue pod's (provisioningData: the token minted,
// the repository's cache made where it was not and its Service awaited), and its snapshot names
// snapshotClass, the cluster's default VolumeSnapshotClass for the claim's driver where it is "".
// A fill runs as a gVisor issue pod does, on runtime.kubernetes.storage_class; a project whose
// issue pods run in a microVM is refused.
func (r *Runtime) NewWarmFill(ctx context.Context, repository ghrepo.Repository, defaultBranch, snapshotClass string) (WarmFill, error) {
	if r.sandboxConfig.Of(workspace.WarmIssue) != SandboxGVisor {
		return WarmFill{}, fmt.Errorf("a warm fill of %s runs as a gVisor issue pod does, and this project's issue pods run in a microVM", repository)
	}
	data, err := r.provisioningData(ctx, repository)
	if err != nil {
		return WarmFill{}, err
	}
	name := dnsName("legion-"+r.project+"-warm-"+repository.Owner()+"-"+repository.Name(), maxNameLength-11) + "-" + strconv.FormatInt(r.clock.Now().Unix(), 10)
	return r.warmFill(name, repository, defaultBranch, snapshotClass, data)
}

// warmFill is NewWarmFill's objects, named name, with data as the provisioning Secret's.
func (r *Runtime) warmFill(name string, repository ghrepo.Repository, defaultBranch, snapshotClass string, data map[string][]byte) (WarmFill, error) {
	value, err := warmRepositoryLabelValue(repository)
	if err != nil {
		return WarmFill{}, err
	}
	labels := func() map[string]string { return map[string]string{labelWarmRepository: value} }
	meta := func(name string) metav1.ObjectMeta {
		return metav1.ObjectMeta{Name: name, Namespace: r.namespace, Labels: labels()}
	}
	kind := issuePod{}
	l := launch{
		spec: runtime.SpawnSpec{Issue: workspace.WarmIssue, Repository: repository, DefaultBranch: defaultBranch},
		name: name, kind: kind, cacheURL: r.cacheURL(CacheSandboxName(r.project, repository)),
	}
	runtimeClass, selector, tolerations := r.placement(l)
	resources := kind.resources(r)
	memory := corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{Medium: corev1.StorageMediumMemory}}
	pod := corev1.Pod{
		ObjectMeta: meta(name),
		Spec: corev1.PodSpec{
			RestartPolicy:                corev1.RestartPolicyNever,
			AutomountServiceAccountToken: new(false),
			ServiceAccountName:           kind.serviceAccount(r),
			EnableServiceLinks:           new(false),
			SecurityContext:              podSecurityContext(),
			RuntimeClassName:             new(runtimeClass),
			NodeSelector:                 selector,
			Tolerations:                  tolerations,
			PriorityClassName:            r.scheduling.PriorityClass,
			Volumes: append(append([]corev1.Volume{{Name: issueVolume, VolumeSource: corev1.VolumeSource{
				PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: name},
			}}}, kind.initVolumes(r, l)...), corev1.Volume{Name: configVolume, VolumeSource: memory}),
			InitContainers: kind.initContainers(r, l),
			Containers: []corev1.Container{{
				Name: warmFillContainer, Image: r.image, Command: []string{r.tools.Legion, "version"},
				Resources: resources, SecurityContext: restrictedContainer(),
			}},
		},
	}
	for i := range pod.Spec.InitContainers {
		kubeletLiteral(&pod.Spec.InitContainers[i])
	}
	snapshot := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": volumeSnapshotGVR.GroupVersion().String(),
		"kind":       volumeSnapshotKind,
		"metadata":   map[string]any{"name": name, "namespace": r.namespace, "labels": map[string]any{labelWarmRepository: value}},
		"spec":       map[string]any{"source": map[string]any{"persistentVolumeClaimName": name}},
	}}
	if snapshotClass != "" {
		if err := unstructured.SetNestedField(snapshot.Object, snapshotClass, "spec", "volumeSnapshotClassName"); err != nil {
			return WarmFill{}, err
		}
	}
	return WarmFill{
		Claim:    corev1.PersistentVolumeClaim{ObjectMeta: meta(name), Spec: claimSpec(r.storageClass, r.volumeSize, kind, nil)},
		Secret:   corev1.Secret{ObjectMeta: meta(secretName(name)), Type: corev1.SecretTypeOpaque, Data: data},
		Pod:      pod,
		Snapshot: snapshot,
	}, nil
}
