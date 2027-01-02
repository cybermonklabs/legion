package sandbox

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	k8stesting "k8s.io/client-go/testing"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

const childIssue = "LEGION-209"

type cleanupRig struct {
	*rig
	root, child, other, probe string
	disks                     map[string]string
	sandboxDeletes            map[string]metav1.DeleteOptions
	pvcDeletes                map[string]metav1.DeleteOptions
}

func newCleanupRig(t *testing.T) *cleanupRig {
	t.Helper()
	return newTreeCleanupRig(t, false)
}

func newTreeCleanupRig(t *testing.T, scopedChild bool) *cleanupRig {
	t.Helper()
	c := &cleanupRig{
		root: SandboxName(rootToken), child: SandboxName(childToken), other: "legion-legion-legion-300", probe: "legion-probe-cleanup",
		disks:          map[string]string{SandboxName(rootToken): issueDiskName(rootToken), SandboxName(childToken): issueDiskName(childToken)},
		sandboxDeletes: map[string]metav1.DeleteOptions{}, pvcDeletes: map[string]metav1.DeleteOptions{},
	}
	rootLabels := claimLabels(rootSpec(t).Role)
	childLabels := map[string]string{labelProject: testProject, labelTree: testTree, labelIssue: childIssue}
	rootSandbox := sandboxObject(t, c.root, "uid-sandbox-root", modeRunning, rootLabels)
	rootSandbox.SetResourceVersion("sandbox-rv-root")
	childSandbox := sandboxObject(t, c.child, "uid-sandbox-child", modeRunning, childLabels)
	childSandbox.SetResourceVersion("sandbox-rv-child")
	if scopedChild {
		s, err := decodeSandbox(withKeptTemplate(t, childSandbox, true))
		if err != nil {
			t.Fatal(err)
		}
		s.Spec.VolumeClaimTemplates[0].Metadata.Labels[labelScopedVolume] = "true"
		childSandbox, err = encodeSandbox(*s)
		if err != nil {
			t.Fatal(err)
		}
	}
	otherSandbox := sandboxObject(t, c.other, "uid-sandbox-other", modeRunning,
		map[string]string{labelProject: testProject, labelTree: "LEGION-300", labelIssue: "LEGION-300"})
	probeSandbox := sandboxObject(t, c.probe, "uid-sandbox-probe", modeRunning,
		map[string]string{labelProject: testProject, labelTree: testTree, labelIssue: testTree, labelProbe: "true"})
	objects := []k8sruntime.Object{rootSandbox, childSandbox, otherSandbox, probeSandbox}
	for sandbox, issue := range map[string]struct {
		uid    types.UID
		labels map[string]string
	}{c.root: {"uid-sandbox-root", rootLabels}, c.child: {"uid-sandbox-child", childLabels}} {
		pod := podObject(sandbox, "uid-pod-"+sandbox, string(issue.uid), issue.labels, runningStatus())
		owner := metav1.OwnerReference{
			APIVersion: "v1", Kind: "Pod", Name: pod.Name, UID: pod.UID, Controller: new(true), BlockOwnerDeletion: new(true),
		}
		if scopedChild && sandbox == c.child {
			owner.APIVersion, owner.Kind, owner.UID = childSandbox.GetAPIVersion(), childSandbox.GetKind(), issue.uid
		}
		objects = append(objects, pod, &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{
			Name: c.disks[sandbox], Namespace: testNamespace, UID: "uid-pvc-" + issue.uid, ResourceVersion: "pvc-rv-" + sandbox,
			OwnerReferences: []metav1.OwnerReference{owner},
		}})
	}
	options := []rigOption{withoutController()}
	if scopedChild {
		options = append(options, withOptions(scopedCodexOptions))
	}
	c.rig = newRig(t, objects, options...)
	c.dyn.PrependReactor("delete", "sandboxes", func(action k8stesting.Action) (bool, k8sruntime.Object, error) {
		delete := action.(k8stesting.DeleteAction)
		options := delete.GetDeleteOptions()
		c.sandboxDeletes[delete.GetName()] = options
		disk, owns := c.disks[delete.GetName()]
		if owns && options.PropagationPolicy != nil && *options.PropagationPolicy == metav1.DeletePropagationForeground {
			if err := c.kube.Tracker().Delete(podsGVR, testNamespace, delete.GetName()); err != nil && !apierrors.IsNotFound(err) {
				return true, nil, err
			}
			if err := c.kube.Tracker().Delete(corev1.SchemeGroupVersion.WithResource("persistentvolumeclaims"), testNamespace, disk); err != nil && !apierrors.IsNotFound(err) {
				return true, nil, err
			}
		}
		return false, nil, nil
	})
	c.kube.PrependReactor("delete", "persistentvolumeclaims", func(action k8stesting.Action) (bool, k8sruntime.Object, error) {
		delete := action.(k8stesting.DeleteAction)
		c.pvcDeletes[delete.GetName()] = delete.GetDeleteOptions()
		return false, nil, nil
	})
	c.clearActions()
	return c
}

func (c *cleanupRig) deletes() []string {
	var out []string
	for _, a := range c.writes() {
		if a.verb == "delete" {
			out = append(out, a.resource+" "+a.name)
		}
	}
	slices.Sort(out)
	return out
}

func (c *cleanupRig) disk(sandbox string) *corev1.PersistentVolumeClaim {
	pvc, err := c.kube.CoreV1().PersistentVolumeClaims(testNamespace).Get(context.Background(), c.disks[sandbox], metav1.GetOptions{})
	if err != nil {
		return nil
	}
	return pvc
}

func TestATreeCleanupForegroundDeletesEveryIssueSandboxAndItsVolume(t *testing.T) {
	t.Parallel()
	c := newCleanupRig(t)
	if err := c.r.CleanupTree(c.ctx, testTree); err != nil {
		t.Fatalf("cleanup: %v", err)
	}
	want := []string{"sandboxes " + c.child, "sandboxes " + c.root}
	slices.Sort(want)
	if got := c.deletes(); !slices.Equal(got, want) {
		t.Fatalf("deletes = %v, want %v", got, want)
	}
	for name, want := range map[string]struct{ uid, version string }{
		c.child: {"uid-sandbox-child", "sandbox-rv-child"},
		c.root:  {"uid-sandbox-root", "sandbox-rv-root"},
	} {
		got := c.sandboxDeletes[name]
		if got.Preconditions == nil || got.Preconditions.UID == nil || got.Preconditions.ResourceVersion == nil ||
			string(*got.Preconditions.UID) != want.uid || *got.Preconditions.ResourceVersion != want.version {
			t.Fatalf("Sandbox %s delete options = %+v, want UID %s and resourceVersion %s", name, got, want.uid, want.version)
		}
		if got.PropagationPolicy == nil || *got.PropagationPolicy != metav1.DeletePropagationForeground {
			t.Fatalf("Sandbox %s delete propagation = %v, want foreground", name, got.PropagationPolicy)
		}
		if c.sandbox(name) != nil || c.disk(name) != nil {
			t.Fatalf("after the cleanup Sandbox %s is %+v and its pod's disk %+v, want both gone", name, c.sandbox(name), c.disk(name))
		}
	}
	if len(c.pvcDeletes) != 0 {
		t.Fatalf("the restricted runtime sent PVC delete requests: %+v", c.pvcDeletes)
	}
	for _, kept := range []string{c.other, c.probe} {
		if c.sandbox(kept) == nil {
			t.Fatalf("the cleanup of %s deleted Sandbox %s", testTree, kept)
		}
	}
}

func TestATreeCleanupListsAgainUntilNoSandboxRemains(t *testing.T) {
	t.Parallel()
	c := newCleanupRig(t)
	late := "legion-legion-legion-210"
	created := false
	c.dyn.PrependReactor("delete", "sandboxes", func(action k8stesting.Action) (bool, k8sruntime.Object, error) {
		if action.(k8stesting.DeleteAction).GetName() == c.child && !created {
			created = true
			object := sandboxObject(t, late, "uid-sandbox-late", modeRunning,
				map[string]string{labelProject: testProject, labelTree: testTree, labelIssue: "LEGION-210"})
			if err := c.dyn.Tracker().Create(sandboxGVR, object, testNamespace); err != nil {
				return true, nil, err
			}
		}
		return false, nil, nil
	})
	if err := c.r.CleanupTree(c.ctx, testTree); err != nil {
		t.Fatalf("cleanup: %v", err)
	}
	want := []string{"sandboxes " + c.child, "sandboxes " + late, "sandboxes " + c.root}
	slices.Sort(want)
	if got := c.deletes(); !slices.Equal(got, want) {
		t.Fatalf("deletes = %v, want %v", got, want)
	}
	if policy := c.sandboxDeletes[late].PropagationPolicy; policy == nil || *policy != metav1.DeletePropagationForeground {
		t.Fatalf("the late Sandbox's delete propagation = %v, want foreground", policy)
	}
}

func TestATreeCleanupListsAgainAfterAConflict(t *testing.T) {
	t.Parallel()
	c := newCleanupRig(t)
	conflicted := false
	c.dyn.PrependReactor("delete", "sandboxes", func(action k8stesting.Action) (bool, k8sruntime.Object, error) {
		if action.(k8stesting.DeleteAction).GetName() == c.root && !conflicted {
			conflicted = true
			return true, nil, apierrors.NewConflict(schema.GroupResource{Group: sandboxGVR.Group, Resource: sandboxGVR.Resource}, c.root, errors.New("the object has been modified"))
		}
		return false, nil, nil
	})
	if err := c.r.CleanupTree(c.ctx, testTree); err != nil {
		t.Fatalf("cleanup after a conflict: %v", err)
	}
	if !conflicted || c.sandbox(c.root) != nil {
		t.Fatalf("conflicted %t, root Sandbox %+v; want the conflict met and the root deleted after it", conflicted, c.sandbox(c.root))
	}
}

func TestATreeCleanupThatFailedFinishesOnItsRetry(t *testing.T) {
	t.Parallel()
	c := newCleanupRig(t)
	failed := false
	c.dyn.PrependReactor("delete", "sandboxes", func(action k8stesting.Action) (bool, k8sruntime.Object, error) {
		if action.(k8stesting.DeleteAction).GetName() == c.root && !failed {
			failed = true
			return true, nil, errors.New("transient Sandbox API failure")
		}
		return false, nil, nil
	})
	if err := c.r.CleanupTree(c.ctx, testTree); err == nil || !strings.Contains(err.Error(), "transient Sandbox API failure") {
		t.Fatalf("first cleanup = %v, want its transient delete failure", err)
	}
	if c.sandbox(c.root) == nil || c.disk(c.root) == nil {
		t.Fatalf("after the failure: root %+v, its pod's disk %+v; want both kept", c.sandbox(c.root), c.disk(c.root))
	}
	var left []string
	for _, name := range []string{c.child, c.root} {
		if c.sandbox(name) != nil {
			left = append(left, "sandboxes "+name)
		}
	}
	slices.Sort(left)
	c.clearActions()
	if err := c.r.CleanupTree(c.ctx, testTree); err != nil {
		t.Fatalf("retried cleanup: %v", err)
	}
	if got := c.deletes(); !slices.Equal(got, left) {
		t.Fatalf("retry deletes = %v, want exactly the Sandboxes the failure left, %v", got, left)
	}
	for _, name := range []string{c.child, c.root} {
		if c.sandbox(name) != nil || c.disk(name) != nil {
			t.Fatalf("after the retry Sandbox %s is %+v and its pod's disk %+v, want both gone", name, c.sandbox(name), c.disk(name))
		}
	}
}

func TestATreeCleanupOfATreeWithNoSandboxWritesNothing(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withoutController())
	g.clearActions()
	if err := g.r.CleanupTree(g.ctx, testTree); err != nil {
		t.Fatalf("cleanup of a tree with no Sandbox: %v", err)
	}
	if writes := g.writes(); len(writes) != 0 {
		t.Fatalf("a tree with no Sandbox wrote %+v", writes)
	}
}

func TestATreeCleanupKeepsTheSandboxOfAnIssueCarriedIntoItsOwnTree(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		opened bool
	}{
		{"carried into a tree admission opened", true},
		{"waiting for admission, or its hand-over still pending", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newCleanupRig(t)
			c.store.homes[childIssue] = childIssue
			if !tc.opened {
				c.store.close(childIssue)
			}
			before, pod, disk := c.sandbox(c.child), c.pod(c.child), c.disk(c.child)
			if before == nil || pod == nil || disk == nil {
				t.Fatal("the carried child did not start with its Sandbox, pod and disk")
			}
			if err := c.r.CleanupTree(c.ctx, testTree); err != nil {
				t.Fatalf("cleanup: %v", err)
			}
			if got, want := c.deletes(), []string{"sandboxes " + c.root}; !slices.Equal(got, want) {
				t.Fatalf("deletes = %v, want %v: the carried child's Sandbox stays with its pod", got, want)
			}
			var patched []string
			for _, w := range c.writes() {
				if w.resource == "sandboxes" && w.verb == "patch" {
					patched = append(patched, w.name)
				}
			}
			if !slices.Equal(patched, []string{c.child}) {
				t.Fatalf("the cleanup patched the Sandboxes %v, want one patch, which moves %s into its own tree", patched, c.child)
			}
			if c.sandbox(c.root) != nil || c.disk(c.root) != nil {
				t.Fatalf("after the cleanup the root's Sandbox is %+v and its pod's disk %+v, want both gone", c.sandbox(c.root), c.disk(c.root))
			}
			kept := c.sandbox(c.child)
			if kept == nil || kept.UID != before.UID || kept.Labels[labelTree] != childIssue || kept.mode() != modeRunning {
				t.Fatalf("the carried child's Sandbox after the cleanup = %+v, want %s running in tree %s", kept, before.UID, childIssue)
			}
			if p, d := c.pod(c.child), c.disk(c.child); p == nil || p.UID != pod.UID || d == nil || d.UID != disk.UID {
				t.Fatalf("the carried child's pod %+v and disk %+v after the cleanup, want pod %s and disk %s kept", p, d, pod.UID, disk.UID)
			}
		})
	}
}

func TestOldTreeCleanupKeepsACarriedChildsScopedDiskInItsOwnTree(t *testing.T) {
	for _, tc := range []struct {
		name string
		reap func(*cleanupRig) error
	}{
		{"tree cleanup", func(c *cleanupRig) error { return c.r.CleanupTree(c.ctx, testTree) }},
		{"orphan sweep", func(c *cleanupRig) error { return c.r.ReconcileOrphans(c.ctx, nil, 0) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, live := range []bool{true, false} {
				t.Run(map[bool]string{true: "admitted", false: "handover pending"}[live], func(t *testing.T) {
					c := newTreeCleanupRig(t, true)
					c.store.close(testTree)
					c.store.mu.Lock()
					c.store.homes[childIssue] = childIssue
					c.store.mu.Unlock()
					if !live {
						c.store.close(childIssue)
					}
					before, disk := c.sandbox(c.child), c.disk(c.child)
					if before == nil || !ownsScopedVolume(before) || disk == nil {
						t.Fatal("the carried child did not start with its own scoped disk")
					}
					if err := tc.reap(c); err != nil {
						t.Fatalf("reap old tree: %v", err)
					}
					if c.sandbox(c.root) != nil || c.disk(c.root) != nil {
						t.Fatal("the old tree's own Sandbox and disk were kept")
					}
					held, heldDisk := c.sandbox(c.child), c.disk(c.child)
					if held == nil || held.UID != before.UID || held.Labels[labelTree] != childIssue ||
						heldDisk == nil || heldDisk.UID != disk.UID {
						t.Fatal("the carried child's Sandbox or disk changed during the old tree's cleanup, or it was not moved into the child's tree")
					}
					spec := childSpec(t)
					spec.Tree = childIssue
					spec.KeepIssueVolume = true
					relabel := launchOf(t, c.r, spec)
					c.clearActions()
					if moved, err := c.r.ensureSandbox(c.ctx, relabel); !errors.Is(err, runtime.ErrSiblingInUse) || moved != nil || len(c.writes()) != 0 {
						t.Fatalf("unknown live launcher allowed relabel, sandbox %v, error %v, writes %d", moved, err, len(c.writes()))
					}
					c.update(c.pod(c.child), func(p *corev1.Pod) {
						p.Spec.Containers = []corev1.Container{legacyIssueLauncher()}
					})
					c.connect(childToken)
					s, err := c.r.ensureSandbox(c.ctx, relabel)
					if err != nil || s == nil || s.UID != before.UID || s.Labels[labelTree] != childIssue {
						t.Fatalf("the carried child's launch did not relabel the kept Sandbox: %+v, %v", s, err)
					}
					c.store.close(childIssue)
					if err := c.r.CleanupTree(c.ctx, childIssue); err != nil {
						t.Fatalf("reap child's own tree: %v", err)
					}
					if c.sandbox(c.child) != nil || c.disk(c.child) != nil {
						t.Fatal("closing the child's own tree kept its Sandbox or disk")
					}
				})
			}
		})
	}
}

func TestTheScopedDiskOfAChildInNoTreeGoesWithItsOldTree(t *testing.T) {
	t.Parallel()
	for name, reap := range map[string]func(*cleanupRig) error{
		"tree cleanup": func(c *cleanupRig) error { return c.r.CleanupTree(c.ctx, testTree) },
		"orphan sweep": func(c *cleanupRig) error { return c.r.ReconcileOrphans(c.ctx, nil, 0) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := newTreeCleanupRig(t, true)
			c.store.close(testTree)
			if s := c.sandbox(c.child); s == nil || !ownsScopedVolume(s) || c.disk(c.child) == nil {
				t.Fatal("the child did not start with its own scoped disk")
			}
			if err := reap(c); err != nil {
				t.Fatalf("reap old tree: %v", err)
			}
			if s, d := c.sandbox(c.child), c.disk(c.child); s != nil || d != nil {
				t.Fatalf("the Sandbox %+v and the disk %+v of a child in no tree were kept", s, d)
			}
		})
	}
}

func TestACarriedChildsLaunchKeepsItsScopedSandboxPodAndDisk(t *testing.T) {
	t.Parallel()
	c := newTreeCleanupRig(t, true)
	c.store.mu.Lock()
	c.store.homes[childIssue] = childIssue
	c.store.mu.Unlock()
	before, pod, disk := c.sandbox(c.child), c.pod(c.child), c.disk(c.child)
	if before == nil || before.Labels[labelTree] != testTree || !ownsScopedVolume(before) || pod == nil || disk == nil {
		t.Fatal("the carried child did not start in its old tree with its pod and its own scoped disk")
	}
	spec := childSpec(t)
	spec.Tree, spec.KeepIssueVolume = childIssue, true
	s, err := c.r.ensureSandbox(c.ctx, launchOf(t, c.r, spec))
	if err != nil || s == nil || s.UID != before.UID || s.Labels[labelTree] != childIssue || s.mode() != modeRunning {
		t.Fatalf("the carried child's launch gave Sandbox %+v, %v; want %s relabelled for %s and running", s, err, before.UID, childIssue)
	}
	if p, d := c.pod(c.child), c.disk(c.child); p == nil || p.UID != pod.UID || d == nil || d.UID != disk.UID {
		t.Fatalf("the carried child's pod %+v and disk %+v after its launch, want pod %s and disk %s kept", p, d, pod.UID, disk.UID)
	}
}

func TestTheSweepKeepsTheSandboxOfAnIssueWhoseHomeIsTheTreeItIsLabelledWith(t *testing.T) {
	t.Parallel()
	name := "legion-legion-legion-209"
	g := newRig(t, []k8sruntime.Object{sandboxObject(t, name, "uid-sandbox-child", modeSuspended,
		map[string]string{labelProject: testProject, labelTree: childIssue, labelIssue: childIssue})}, withoutController())
	g.store.close(childIssue)
	g.store.homes[childIssue] = childIssue
	if err := g.r.ReconcileOrphans(g.ctx, nil, 0); err != nil {
		t.Fatal(err)
	}
	if s := g.sandbox(name); s == nil || s.UID != "uid-sandbox-child" {
		t.Fatalf("the sweep deleted the Sandbox of %s, whose home is the tree it is labelled with", childIssue)
	}
	delete(g.store.homes, childIssue)
	if err := g.r.ReconcileOrphans(g.ctx, nil, 0); err != nil {
		t.Fatal(err)
	}
	if s := g.sandbox(name); s != nil {
		t.Fatalf("the Sandbox of %s = %+v, want it swept once the issue belonged to no tree", childIssue, s)
	}
}

func TestReconcileOrphansRetiresProjectRulesFromKeptSandbox(t *testing.T) {
	t.Parallel()
	const configMap = "example-config"

	name := "legion-legion-legion-209"
	labels := map[string]string{labelProject: testProject, labelTree: childIssue, labelIssue: childIssue}
	want := withKeptTemplate(t, sandboxObject(t, name, "uid-sandbox-child", modeSuspended, labels,
		condition(conditionSuspended, "True", "PodTerminated", 2)), true)
	podSpec := &corev1.PodSpec{
		Containers: []corev1.Container{{
			Name: workerContainer, Image: "example.com/worker:1",
			VolumeMounts: []corev1.VolumeMount{{Name: issueVolume, MountPath: TreeRoot}, {Name: "scratch", MountPath: "/scratch"}},
		}},
		Volumes: []corev1.Volume{{Name: "scratch", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}}},
	}
	setPodSpec := func(obj *unstructured.Unstructured, spec *corev1.PodSpec) {
		raw, err := k8sruntime.DefaultUnstructuredConverter.ToUnstructured(spec)
		if err != nil {
			t.Fatal(err)
		}
		if err := unstructured.SetNestedMap(obj.Object, raw, "spec", "podTemplate", "spec"); err != nil {
			t.Fatal(err)
		}
	}
	setPodSpec(want, podSpec)
	held := want.DeepCopy()
	podSpec.Volumes = append(podSpec.Volumes, corev1.Volume{Name: "project-rules", VolumeSource: corev1.VolumeSource{
		ConfigMap: &corev1.ConfigMapVolumeSource{
			LocalObjectReference: corev1.LocalObjectReference{Name: configMap},
			Items:                []corev1.KeyToPath{{Key: "rules.md", Path: "rules.md"}},
		},
	}})
	podSpec.Containers[0].VolumeMounts = append(podSpec.Containers[0].VolumeMounts, corev1.VolumeMount{
		Name: "project-rules", MountPath: HomeMountsDir + "/.omp/profiles/legion/agent/RULES.md", SubPath: "rules.md", ReadOnly: true,
	})
	setPodSpec(held, podSpec)

	g := newRig(t, []k8sruntime.Object{held}, withoutController(), withOptions(func(o *Options) {
		o.RetireProjectRulesConfigMap = configMap
		o.RetireProjectRulesApply = true
	}))
	g.store.close(childIssue)
	g.store.homes[childIssue] = childIssue
	if err := g.r.ReconcileOrphans(g.ctx, nil, 0); err != nil {
		t.Fatal(err)
	}

	got, err := g.r.sandboxClient().Get(g.ctx, name, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("read the kept Sandbox after reconciliation: %v", err)
	}
	if got.GetUID() != want.GetUID() || got.GetDeletionTimestamp() != nil {
		t.Fatalf("the kept Sandbox has UID %q and deletion timestamp %v, want UID %q and no deletion timestamp",
			got.GetUID(), got.GetDeletionTimestamp(), want.GetUID())
	}
	if !reflect.DeepEqual(got.Object["status"], want.Object["status"]) {
		t.Errorf("stored Sandbox status = %v, want unchanged %v", got.Object["status"], want.Object["status"])
	}
	if !reflect.DeepEqual(got.Object["spec"], want.Object["spec"]) {
		t.Errorf("stored Sandbox spec = %v, want the same spec without the project-rules volume and mount: %v",
			got.Object["spec"], want.Object["spec"])
	}
}

func TestATreeCleanupLeavesASandboxTheNewTreeRelabelledFirst(t *testing.T) {
	t.Parallel()
	c := newCleanupRig(t)
	var mu sync.Mutex
	var childDeletes int
	c.dyn.PrependReactor("delete", "sandboxes", func(action k8stesting.Action) (bool, k8sruntime.Object, error) {
		mu.Lock()
		defer mu.Unlock()
		if action.(k8stesting.DeleteAction).GetName() != c.child {
			return false, nil, nil
		}
		childDeletes++
		if childDeletes > 1 {
			return false, nil, nil
		}
		object, err := c.dyn.Tracker().Get(sandboxGVR, testNamespace, c.child)
		if err != nil {
			return true, nil, err
		}
		u := object.(*unstructured.Unstructured)
		labels := u.GetLabels()
		labels[labelTree] = labelValue(childIssue)
		u.SetLabels(labels)
		u.SetResourceVersion("sandbox-rv-child-relabelled")
		if err := c.dyn.Tracker().Update(sandboxGVR, u, testNamespace); err != nil {
			return true, nil, err
		}
		return true, nil, apierrors.NewConflict(schema.GroupResource{Group: sandboxGVR.Group, Resource: sandboxGVR.Resource}, c.child,
			errors.New("the object has been modified"))
	})
	if err := c.r.CleanupTree(c.ctx, testTree); err != nil {
		t.Fatalf("cleanup: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if childDeletes != 1 {
		t.Fatalf("deletes of the relabelled Sandbox = %d, want the one its new tree's write refused", childDeletes)
	}
	if s := c.sandbox(c.child); s == nil || s.UID != "uid-sandbox-child" || s.Labels[labelTree] != labelValue(childIssue) {
		t.Fatalf("the relabelled Sandbox after the cleanup = %+v, want it as the new tree's launch left it", s)
	}
	if c.sandbox(c.root) != nil {
		t.Fatalf("the root's Sandbox = %+v, want the rest of the tree deleted", c.sandbox(c.root))
	}
}
