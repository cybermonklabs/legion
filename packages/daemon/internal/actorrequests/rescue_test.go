package actorrequests

import (
	"bytes"
	"context"
	"io"
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/sjawhar/legion/daemon/internal/runtime/actors/substrate"
)

const rescueImage = "us-docker.pkg.dev/theorem/copy@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

// shareServer is the rescue share's address in the tests: a private IPv4 address.
const shareServer = "10.204.0.18"

// shareVolume is the work volume object of issueActor, as Agent Substrate answers it: a managed
// volume of the NFS driver in the directory provisioned-name of the share's export /work, whose
// own status names the actor as its owner. change, when set, changes it.
func shareVolume(change func(*substrate.Volume)) substrate.Volume {
	v := substrate.Volume{Atespace: infraAtespace, Name: "work-old-actor", UID: "63fac5cc-9051-41ad-bc16-7640da97f315",
		Owner:   substrate.Ref{Atespace: infraAtespace, Name: "old-actor", UID: issueActor},
		Managed: true, Driver: RescueDriver, Handle: shareServer + "#work#provisioned-name##",
		Context: map[string]string{"server": shareServer, "share": "/work", "subDir": "provisioned-name"}}
	if change != nil {
		change(&v)
	}
	return v
}

// RescueDir takes the actor's directory on the rescue share only from the work volume object that
// the owner's record names, and only when the object's own status names the record's actor as its
// owner and places the volume, by its volume context and its CSI handle alike, in one directory of
// the export /work of the share server the rescue mounts. Each refused volume is one that the
// rescue pod's subPath would otherwise read: another actor's directory, a directory of another
// share, or a path out of the share's directory.
func TestTheRescueDirectoryIsTheActorsOwnVolumeOnTheShare(t *testing.T) {
	t.Parallel()
	actor := substrate.Ref{Atespace: infraAtespace, Name: "old-actor", UID: issueActor}
	dir, err := RescueDir(shareVolume(nil), actor, "work-old-actor", shareServer)
	if err != nil || dir != "provisioned-name" {
		t.Fatalf("RescueDir of the actor's own volume = %q, %v; want provisioned-name", dir, err)
	}
	for _, tc := range []struct {
		name   string
		volume substrate.Volume
		server string
	}{
		{"a volume another actor UID owns", shareVolume(func(v *substrate.Volume) { v.Owner.UID = otherActor }), shareServer},
		{"a volume an actor of another name owns", shareVolume(func(v *substrate.Volume) { v.Owner.Name = "another" }), shareServer},
		{"a volume an actor of another atespace owns", shareVolume(func(v *substrate.Volume) { v.Owner.Atespace = "legion-bet" }), shareServer},
		{"a volume no actor owns", shareVolume(func(v *substrate.Volume) { v.Owner = substrate.Ref{} }), shareServer},
		{"a volume object of another name", shareVolume(func(v *substrate.Volume) { v.Name = "work-other" }), shareServer},
		{"a volume object of another atespace", shareVolume(func(v *substrate.Volume) { v.Atespace = "legion-bet" }), shareServer},
		{"a volume object with no UID", shareVolume(func(v *substrate.Volume) { v.UID = "" }), shareServer},
		{"a volume Agent Substrate does not manage", shareVolume(func(v *substrate.Volume) { v.Managed = false }), shareServer},
		{"a volume of another driver", shareVolume(func(v *substrate.Volume) { v.Driver = "filestore.csi.storage.gke.io" }), shareServer},
		{"a volume on another share server", shareVolume(func(v *substrate.Volume) {
			v.Context["server"] = "10.204.0.26"
			v.Handle = "10.204.0.26#work#provisioned-name##"
		}), shareServer},
		{"a volume of another share", shareVolume(func(v *substrate.Volume) { v.Context["share"] = "/" }), shareServer},
		{"a nested directory", shareVolume(func(v *substrate.Volume) {
			v.Context["subDir"] = "provisioned-name/inner"
			v.Handle = shareServer + "#work#provisioned-name/inner##"
		}), shareServer},
		{"a directory out of the share's directory", shareVolume(func(v *substrate.Volume) {
			v.Context["subDir"] = "../neighbor"
			v.Handle = shareServer + "#work#../neighbor##"
		}), shareServer},
		{"no directory", shareVolume(func(v *substrate.Volume) {
			delete(v.Context, "subDir")
			v.Handle = shareServer + "#work###"
		}), shareServer},
		{"a handle naming another directory", shareVolume(func(v *substrate.Volume) { v.Handle = shareServer + "#work#neighbor##" }), shareServer},
		{"a handle naming another server", shareVolume(func(v *substrate.Volume) { v.Handle = "10.204.0.26#work#provisioned-name##" }), shareServer},
		{"a handle naming another export", shareVolume(func(v *substrate.Volume) { v.Handle = shareServer + "#data#provisioned-name##" }), shareServer},
		{"a handle of another shape", shareVolume(func(v *substrate.Volume) { v.Handle = shareServer + "#work#provisioned-name" }), shareServer},
		{"a rescue whose share server is no private IPv4 address", shareVolume(func(v *substrate.Volume) {
			v.Context["server"] = "filestore.internal"
			v.Handle = "filestore.internal#work#provisioned-name##"
		}), "filestore.internal"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if dir, err := RescueDir(tc.volume, actor, "work-old-actor", tc.server); err == nil {
				t.Fatalf("RescueDir = %q, want a refusal", dir)
			}
		})
	}
}

// productionPlacement is production's rescue placement, as agent-infra's workernodes gives it: the
// shared microVM compute class, and its two taints.
var productionPlacement = Placement{
	NodeSelector: map[string]string{"cloud.google.com/compute-class": "shared-microvm"},
	Tolerations: []corev1.Toleration{
		{Key: "cloud.google.com/compute-class", Operator: corev1.TolerationOpEqual, Value: "shared-microvm", Effect: corev1.TaintEffectNoSchedule},
		{Key: "sandbox.gke.io/runtime", Operator: corev1.TolerationOpEqual, Value: "microvm", Effect: corev1.TaintEffectNoSchedule},
	},
}

// A rescue copies /work from the rescue pod of actor-rescue that the caller names, less PID 1's
// state directory, and deletes the pod. The pod's one volume is the share's one claim,
// actor-rescue-share, read-only, and its one mount is only the actor's own directory of it, as the
// subPath, read-only at /work. The pod carries exactly the node selector and the tolerations of its
// placement, which the share's admission requires, and no other key. A directory that is not one
// directory of the share, and a placement the admission cannot admit, are refused before any pod.
func TestTheRescuePodMountsOnlyTheActorsDirectoryReadOnly(t *testing.T) {
	t.Parallel()
	kube := fake.NewClientset()
	var mu sync.Mutex
	var created *corev1.Pod
	creates, deleted := 0, false
	kube.PrependReactor("create", "pods", func(action k8stesting.Action) (bool, k8sruntime.Object, error) {
		pod := action.(k8stesting.CreateAction).GetObject().(*corev1.Pod).DeepCopy()
		pod.UID = types.UID("9a9a9a9a-0000-4000-8000-000000000001")
		mu.Lock()
		created = pod.DeepCopy()
		creates++
		mu.Unlock()
		return true, pod, nil
	})
	kube.PrependReactor("get", "pods", func(action k8stesting.Action) (bool, k8sruntime.Object, error) {
		mu.Lock()
		defer mu.Unlock()
		if created == nil || deleted {
			return true, nil, apierrors.NewNotFound(schema.GroupResource{Resource: "pods"}, action.(k8stesting.GetAction).GetName())
		}
		pod := created.DeepCopy()
		pod.Status.Phase = corev1.PodRunning
		pod.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: rescueContainer, State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}}}
		return true, pod, nil
	})
	kube.PrependReactor("delete", "pods", func(action k8stesting.Action) (bool, k8sruntime.Object, error) {
		mu.Lock()
		defer mu.Unlock()
		deleted = true
		return true, nil, nil
	})
	var command []string
	exec := func(_ context.Context, pod, container string, cmd []string, out io.Writer) error {
		command = append([]string{pod, container}, cmd...)
		_, err := io.WriteString(out, "tar bytes")
		return err
	}
	var out bytes.Buffer
	if err := CopyDir(context.Background(), kube.CoreV1().Pods(RescueNamespace), exec, "provisioned-name", "rescue-x1", rescueImage, productionPlacement, &out); err != nil {
		t.Fatalf("CopyDir = %v", err)
	}
	if out.String() != "tar bytes" || !deleted {
		t.Fatalf("CopyDir wrote %q, deleted the pod %t; want the archive and the pod deleted", out.String(), deleted)
	}
	if want := []string{"rescue-x1", rescueContainer, "tar", "-C", "/work", "--exclude=./" + ActorStateDir, "-cf", "-", "."}; !slices.Equal(command, want) {
		t.Errorf("the copy ran %q, want %q", command, want)
	}
	spec := created.Spec
	// The names are written out, not taken from RescueNamespace and RescueShareClaim: agent-infra's
	// sessions program declares the claim actor-rescue/actor-rescue-share, and a pod that names any
	// other claim mounts nothing.
	if created.Name != "rescue-x1" || created.Namespace != "actor-rescue" || spec.ServiceAccountName != RescueAccount || *spec.AutomountServiceAccountToken {
		t.Errorf("the rescue pod is %s/%s as %s (token mounted %t), want actor-rescue's pod rescue-x1 as %s with no token",
			created.Namespace, created.Name, spec.ServiceAccountName, *spec.AutomountServiceAccountToken, RescueAccount)
	}
	wantVolumes := []corev1.Volume{{Name: "work", VolumeSource: corev1.VolumeSource{
		PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: "actor-rescue-share", ReadOnly: true}}}}
	if !reflect.DeepEqual(spec.Volumes, wantVolumes) {
		t.Errorf("the rescue pod's volumes are %+v, want only the claim actor-rescue/actor-rescue-share, read-only", spec.Volumes)
	}
	wantMounts := []corev1.VolumeMount{{Name: "work", MountPath: "/work", SubPath: "provisioned-name", ReadOnly: true}}
	if len(spec.Containers) != 1 || len(spec.InitContainers) != 0 || !reflect.DeepEqual(spec.Containers[0].VolumeMounts, wantMounts) {
		t.Errorf("the rescue pod's containers mount %+v, want one container that mounts only the actor's directory provisioned-name, read-only, at /work", spec.Containers)
	}
	if !maps.Equal(spec.NodeSelector, productionPlacement.NodeSelector) || !slices.Equal(spec.Tolerations, productionPlacement.Tolerations) {
		t.Errorf("the rescue pod has the node selector %v and the tolerations %+v, want exactly %v and %+v",
			spec.NodeSelector, spec.Tolerations, productionPlacement.NodeSelector, productionPlacement.Tolerations)
	}
	withToleration := func(t corev1.Toleration) Placement {
		return Placement{NodeSelector: productionPlacement.NodeSelector, Tolerations: []corev1.Toleration{t}}
	}
	for name, c := range map[string]struct {
		dir, image string
		placement  Placement
		want       string
	}{
		"no directory":                  {"", rescueImage, productionPlacement, "the actor's one directory on the share"},
		"a nested directory":            {"provisioned-name/inner", rescueImage, productionPlacement, "the actor's one directory on the share"},
		"the share's parent":            {"..", rescueImage, productionPlacement, "the actor's one directory on the share"},
		"an image by tag":               {"provisioned-name", "us-docker.pkg.dev/theorem/copy:latest", productionPlacement, "digest-pinned copy image"},
		"no node selector":              {"provisioned-name", rescueImage, Placement{Tolerations: productionPlacement.Tolerations}, "needs a node selector"},
		"a node selector with no value": {"provisioned-name", rescueImage, Placement{NodeSelector: map[string]string{"ate.theorem.dev/worker-class": ""}}, "is not a label and a value"},
		"a toleration by Exists": {"provisioned-name", rescueImage, withToleration(corev1.Toleration{Key: "sandbox.gke.io/runtime", Operator: corev1.TolerationOpExists,
			Effect: corev1.TaintEffectNoSchedule}), "the operator Equal"},
		"a toleration with no operator written": {"provisioned-name", rescueImage, withToleration(corev1.Toleration{Key: "sandbox.gke.io/runtime", Value: "microvm",
			Effect: corev1.TaintEffectNoSchedule}), "the operator Equal"},
		"a toleration with no effect": {"provisioned-name", rescueImage, withToleration(corev1.Toleration{Key: "sandbox.gke.io/runtime", Operator: corev1.TolerationOpEqual,
			Value: "microvm"}), "no taint effect"},
	} {
		if err := CopyDir(context.Background(), kube.CoreV1().Pods(RescueNamespace), exec, c.dir, "rescue-x1", c.image, c.placement, io.Discard); err == nil ||
			!strings.Contains(err.Error(), c.want) {
			t.Errorf("CopyDir with %s = %v, want a refusal naming %q before any pod", name, err, c.want)
		}
	}
	if creates != 1 {
		t.Errorf("the rescues made %d pods, want only the first: each refused one before any pod", creates)
	}
}

// A worker pool takes the placement of its class: the class of its own name, or the longest class
// whose name and a `-` begin it. A pool of no configured class, and no pool, are refused.
func TestAWorkerPoolTakesThePlacementOfItsClass(t *testing.T) {
	t.Parallel()
	staging := func(class string) Placement {
		return Placement{NodeSelector: map[string]string{"ate.theorem.dev/worker-class": class},
			Tolerations: []corev1.Toleration{{Key: "ate.dev/sandboxClass", Operator: corev1.TolerationOpEqual, Value: "microvm", Effect: corev1.TaintEffectNoSchedule}}}
	}
	placements := Placements{"mvm-4g": staging("mvm-4g"), "mvm-8g": staging("mvm-8g"), "mvm-16g": staging("mvm-16g"), "mvm-16g-big": staging("mvm-16g")}
	for pool, want := range map[string]string{"mvm-8g": "mvm-8g", "mvm-8g-default": "mvm-8g", "mvm-16g-a.b": "mvm-16g", "mvm-16g-big-1": "mvm-16g-big"} {
		class, placement, err := placements.For(pool)
		if err != nil || class != want || !maps.Equal(placement.NodeSelector, placements[want].NodeSelector) {
			t.Errorf("For(%q) = %q, %+v, %v; want the class %s and its placement", pool, class, placement, err, want)
		}
	}
	for _, pool := range []string{"", "mvm-8gx", "default-pool", "stg-mvm-8g"} {
		if class, _, err := placements.For(pool); err == nil {
			t.Errorf("For(%q) = %q, want a refusal: the pool is of no configured class", pool, class)
		}
	}
}

// A rescue pod is gone only once the cluster answers NotFound for its name: RemovePod deletes a pod
// that is there and answers false while it terminates, since its containers may still mount the
// claim; an error of the read is no answer.
//
// Control: a RemovePod that takes a delete that succeeded for the pod's removal answers true for the
// pod that still terminates.
func TestARescuePodIsGoneOnlyOnceItsNameIsNotFound(t *testing.T) {
	t.Parallel()
	kube := fake.NewClientset()
	var mu sync.Mutex
	present, deletes, readErr := true, 0, error(nil)
	kube.PrependReactor("delete", "pods", func(action k8stesting.Action) (bool, k8sruntime.Object, error) {
		mu.Lock()
		defer mu.Unlock()
		deletes++
		if !present {
			return true, nil, apierrors.NewNotFound(schema.GroupResource{Resource: "pods"}, action.(k8stesting.DeleteAction).GetName())
		}
		return true, nil, nil
	})
	kube.PrependReactor("get", "pods", func(action k8stesting.Action) (bool, k8sruntime.Object, error) {
		mu.Lock()
		defer mu.Unlock()
		if readErr != nil {
			return true, nil, readErr
		}
		if !present {
			return true, nil, apierrors.NewNotFound(schema.GroupResource{Resource: "pods"}, action.(k8stesting.GetAction).GetName())
		}
		return true, &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: RescueNamespace, Name: "rescue-x1"}}, nil
	})
	pods := kube.CoreV1().Pods(RescueNamespace)
	if gone, err := RemovePod(context.Background(), pods, "rescue-x1"); err != nil || gone || deletes != 1 {
		t.Fatalf("RemovePod of a pod that terminates = %t, %v (deletes %d), want false after one delete", gone, err, deletes)
	}
	mu.Lock()
	readErr = apierrors.NewServiceUnavailable("the cluster does not answer")
	mu.Unlock()
	if gone, err := RemovePod(context.Background(), pods, "rescue-x1"); err == nil || gone {
		t.Fatalf("RemovePod whose read fails = %t, %v, want an error and not gone", gone, err)
	}
	mu.Lock()
	present, readErr = false, nil
	mu.Unlock()
	if gone, err := RemovePod(context.Background(), pods, "rescue-x1"); err != nil || !gone {
		t.Fatalf("RemovePod of a pod whose name is not found = %t, %v, want gone", gone, err)
	}
}
