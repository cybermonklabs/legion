package sandbox

import (
	"context"
	"reflect"
	"slices"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	k8stesting "k8s.io/client-go/testing"
)

const retirementTestConfigMap = "example-config"

func retirementFixture(t *testing.T) (clean sandbox, legacy corev1.PodSpec) {
	t.Helper()
	r, err := configure(testOptions())
	if err != nil {
		t.Fatal(err)
	}
	clean = r.sandboxManifest(launchOf(t, r, rootSpec(t)))
	clean.UID = "uid-sandbox-running"
	clean.ResourceVersion = "1"
	clean.Generation = 2
	clean.CreationTimestamp = metav1.NewTime(rigNow)
	clean.Spec.OperatingMode = modeRunning
	if len(clean.Spec.VolumeClaimTemplates) != 0 {
		t.Fatal("the running issue fixture must have an ephemeral workspace")
	}
	clean.Spec.PodTemplate.Spec.Volumes = append(clean.Spec.PodTemplate.Spec.Volumes, corev1.Volume{
		Name: "project-settings",
		VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{
			LocalObjectReference: corev1.LocalObjectReference{Name: retirementTestConfigMap},
			Items:                []corev1.KeyToPath{{Key: "other.md", Path: "other.md"}},
		}},
	})
	legacy = *clean.Spec.PodTemplate.Spec.DeepCopy()
	legacy.Volumes = slices.Insert(legacy.Volumes, 0, corev1.Volume{
		Name: "project-rules",
		VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{
			LocalObjectReference: corev1.LocalObjectReference{Name: retirementTestConfigMap},
			Items:                []corev1.KeyToPath{{Key: "rules.md", Path: "rules.md"}},
		}},
	})
	mount := corev1.VolumeMount{
		Name: "project-rules", MountPath: "/home/legion/.omp/profiles/legion/agent/RULES.md",
		SubPath: "rules.md", ReadOnly: true,
	}
	legacy.Containers[0].VolumeMounts = slices.Insert(legacy.Containers[0].VolumeMounts, 0, mount)
	mount.MountPath = HomeMountsDir + "/.omp/profiles/legion/agent/RULES.md"
	legacy.Containers[0].VolumeMounts = append(legacy.Containers[0].VolumeMounts, mount)
	return clean, legacy
}

func retirementObject(t *testing.T, s sandbox, spec corev1.PodSpec) *unstructured.Unstructured {
	t.Helper()
	s.Spec.PodTemplate.Spec = spec
	u, err := encodeSandbox(s)
	if err != nil {
		t.Fatal(err)
	}
	if err := unstructured.SetNestedField(u.Object, "Retain", "spec", "shutdownPolicy"); err != nil {
		t.Fatal(err)
	}
	return u
}

func retirementRead(t *testing.T, g *rig, name string) *unstructured.Unstructured {
	t.Helper()
	u, err := g.r.sandboxClient().Get(g.ctx, name, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func TestReconcileOrphansProjectRulesRetirementOptInAndIdempotence(t *testing.T) {
	t.Parallel()
	clean, legacy := retirementFixture(t)
	want := retirementObject(t, clean, clean.Spec.PodTemplate.Spec)
	held := retirementObject(t, clean, legacy)
	pod := podObject(clean.Name, "uid-pod-running", string(clean.UID), clean.Labels, runningStatusOf(legacy))
	pod.Spec = *legacy.DeepCopy()
	neighbor := want.DeepCopy()
	neighbor.SetName("legion-example-neighbor")
	neighbor.SetUID("uid-sandbox-clean-neighbor")
	for _, tc := range []struct {
		name, target string
	}{
		{name: "disabled"},
		{name: "enabled", target: retirementTestConfigMap},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newRig(t, []k8sruntime.Object{held, pod, neighbor}, withoutController(), withOptions(func(o *Options) {
				o.RetireProjectRulesConfigMap = tc.target
			}))
			g.clearActions()
			if err := g.r.ReconcileOrphans(g.ctx, nil, 0); err != nil {
				t.Fatal(err)
			}
			requests := g.requests()
			got := retirementRead(t, g, clean.Name)
			writes := g.writes()
			if tc.target == "" {
				if !reflect.DeepEqual(got.Object, held.Object) || len(requests) != 0 {
					t.Fatalf("disabled maintenance changed the template or sent requests: %v", requests)
				}
				return
			}
			if slices.ContainsFunc(requests, func(a action) bool {
				return a.verb == "get" && a.resource == "sandboxes" && a.name == neighbor.GetName()
			}) {
				t.Error("maintenance read the clean neighbor from the API")
			}
			if len(writes) != 1 || writes[0].verb != "patch" || writes[0].name != clean.Name || writes[0].resource != "sandboxes" || writes[0].subresource != "" {
				t.Fatalf("first pass writes = %v, want only a Sandbox patch", writes)
			}
			got.SetGeneration(want.GetGeneration())
			got.SetResourceVersion(want.GetResourceVersion())
			if !reflect.DeepEqual(got.Object, want.Object) {
				t.Error("the running issue template changed beyond the retired volume and mounts, or they remain")
			}
			if got := retirementRead(t, g, neighbor.GetName()); !reflect.DeepEqual(got.Object, neighbor.Object) {
				t.Error("the clean neighbor changed")
			}
			if got := g.pod(clean.Name); !reflect.DeepEqual(got, pod) {
				t.Error("the existing issue Pod changed")
			}
			g.clearActions()
			if err := g.r.ReconcileOrphans(g.ctx, nil, 0); err != nil {
				t.Fatal(err)
			}
			if writes := g.writes(); len(writes) != 0 {
				t.Errorf("second pass writes = %v, want none", writes)
			}
		})
	}
}

func TestReconcileOrphansRefusesMalformedProjectRulesAndSweepsOtherSandboxes(t *testing.T) {
	t.Parallel()
	clean, legacy := retirementFixture(t)
	for _, tc := range []struct {
		name string
		edit func(*corev1.PodSpec)
	}{
		{"mixed keys", func(s *corev1.PodSpec) {
			cm := s.Volumes[0].ConfigMap
			cm.Items = append(cm.Items, corev1.KeyToPath{Key: "other.md", Path: "other.md"})
		}},
		{"mixed sources", func(s *corev1.PodSpec) {
			s.Volumes[0].EmptyDir = &corev1.EmptyDirVolumeSource{}
		}},
		{"omitted items", func(s *corev1.PodSpec) {
			s.Volumes[0].ConfigMap.Items = nil
		}},
		{"no rules mounts", func(s *corev1.PodSpec) {
			s.Containers[0].VolumeMounts = slices.DeleteFunc(s.Containers[0].VolumeMounts,
				func(m corev1.VolumeMount) bool { return m.Name == "project-rules" })
		}},
		{"another ConfigMap", func(s *corev1.PodSpec) {
			s.Volumes[0].ConfigMap.Name = "unconfigured-config"
		}},
		{"another volume name", func(s *corev1.PodSpec) {
			v := s.Volumes[0].DeepCopy()
			v.Name = "unexpected-rules"
			s.Volumes = append(s.Volumes, *v)
		}},
		{"projected source", func(s *corev1.PodSpec) {
			s.Volumes = append(s.Volumes, corev1.Volume{
				Name: "unexpected-projection",
				VolumeSource: corev1.VolumeSource{Projected: &corev1.ProjectedVolumeSource{
					Sources: []corev1.VolumeProjection{{ConfigMap: &corev1.ConfigMapProjection{
						LocalObjectReference: corev1.LocalObjectReference{Name: retirementTestConfigMap},
						Items:                []corev1.KeyToPath{{Key: "rules.md", Path: "rules.md"}},
					}}},
				}},
			})
		}},
		{"unexpected init mount", func(s *corev1.PodSpec) {
			s.InitContainers[0].VolumeMounts = append(s.InitContainers[0].VolumeMounts,
				corev1.VolumeMount{Name: "project-rules", MountPath: "/unexpected", ReadOnly: true, SubPath: "rules.md"})
		}},
		{"subPath expression", func(s *corev1.PodSpec) {
			s.Containers[0].VolumeMounts[0].SubPathExpr = "$(UNEXPECTED)"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spec := legacy.DeepCopy()
			tc.edit(spec)
			held := retirementObject(t, clean, *spec)
			orphan := sandboxObject(t, "legion-example-orphan", "uid-sandbox-orphan", modeSuspended,
				map[string]string{labelProject: testProject, labelIssue: childIssue, labelTree: childIssue})
			g := newRig(t, []k8sruntime.Object{held, orphan}, withoutController(), withOptions(func(o *Options) {
				o.RetireProjectRulesConfigMap = retirementTestConfigMap
			}))
			g.store.close(childIssue)
			g.clearActions()
			if err := g.r.ReconcileOrphans(g.ctx, nil, 0); err != nil {
				t.Fatal(err)
			}
			if !slices.ContainsFunc(g.requests(), func(a action) bool {
				return a.verb == "get" && a.resource == "sandboxes" && a.name == clean.Name
			}) {
				t.Fatal("the malformed template was not read from the API")
			}
			if got := retirementRead(t, g, clean.Name); !reflect.DeepEqual(got.Object, held.Object) {
				t.Error("the unexpected projection was modified")
			}
			if writes := g.writes(); len(writes) != 1 || writes[0].verb != "delete" || writes[0].name != orphan.GetName() {
				t.Errorf("writes = %v, want only the unrelated orphan's deletion", writes)
			}
			if got := g.sandbox(orphan.GetName()); got != nil {
				t.Error("the unrelated orphan was not swept")
			}
		})
	}
}

type retirementTimeoutLimiter struct {
	*fakeLimiter
	wait func(context.Context) error
}

func (l retirementTimeoutLimiter) Wait(ctx context.Context) error { return l.wait(ctx) }

func TestReconcileOrphansProjectRulesRetirementTimeoutDoesNotFailSweep(t *testing.T) {
	t.Parallel()
	clean, legacy := retirementFixture(t)
	held := retirementObject(t, clean, legacy)
	orphan := sandboxObject(t, "legion-example-orphan", "uid-sandbox-orphan", modeSuspended,
		map[string]string{labelProject: testProject, labelIssue: childIssue, labelTree: childIssue})
	type sweepKey struct{}
	ctx := context.WithValue(context.Background(), sweepKey{}, true)
	var g *rig
	var timedOut bool
	limiter := retirementTimeoutLimiter{fakeLimiter: newFakeLimiter(1, 1), wait: func(ctx context.Context) error {
		deadline, bounded := ctx.Deadline()
		if ctx.Value(sweepKey{}) != true || !bounded {
			return nil
		}
		timedOut = true
		if time.Until(deadline) > 5*time.Second {
			t.Error("maintenance has no short deadline of its own")
		}
		if got := g.sandbox(orphan.GetName()); got != nil {
			t.Error("maintenance started before ordinary reconciliation deleted the orphan")
		}
		return context.DeadlineExceeded
	}}
	g = newRig(t, []k8sruntime.Object{held, orphan}, withoutController(), withClientLimiter(limiter), withOptions(func(o *Options) {
		o.RetireProjectRulesConfigMap = retirementTestConfigMap
	}))
	g.store.close(childIssue)
	g.clearActions()
	if err := g.r.ReconcileOrphans(ctx, nil, 0); err != nil {
		t.Fatalf("optional timeout failed boot's ordinary reconciliation: %v", err)
	}
	if !timedOut {
		t.Error("maintenance did not reach the client with its own deadline")
	}
	if got := retirementRead(t, g, clean.Name); !reflect.DeepEqual(got.Object, held.Object) {
		t.Error("retirement changed the template after a timeout")
	}
	if writes := g.writes(); len(writes) != 1 || writes[0].verb != "delete" || writes[0].name != orphan.GetName() {
		t.Errorf("writes = %v, want only the unrelated orphan's deletion", writes)
	}
}

func TestReconcileOrphansProjectRulesRetirementFences(t *testing.T) {
	t.Parallel()
	clean, legacy := retirementFixture(t)
	for _, tc := range []struct {
		name       string
		verb       string
		change     func(*unstructured.Unstructured)
		wantWrites int
		migrates   bool
	}{
		{"replacement before GET", "get", func(u *unstructured.Unstructured) { u.SetUID("replacement") }, 0, false},
		{"replacement after GET", "patch", func(u *unstructured.Unstructured) { u.SetUID("replacement") }, 1, false},
		{"new version after GET", "patch", func(u *unstructured.Unstructured) { u.SetResourceVersion("2") }, 1, false},
		{"new version before GET", "get", func(u *unstructured.Unstructured) { u.SetResourceVersion("2") }, 1, true},
		{"project changed before GET", "get", func(u *unstructured.Unstructured) {
			labels := u.GetLabels()
			labels[labelProject] = "another-project"
			u.SetLabels(labels)
		}, 0, false},
		{"kind changed before GET", "get", func(u *unstructured.Unstructured) {
			u.SetLabels(map[string]string{labelProject: testProject, labelRole: "controller"})
		}, 0, false},
		{"deleting before GET", "get", func(u *unstructured.Unstructured) {
			now := metav1.NewTime(rigNow)
			u.SetDeletionTimestamp(&now)
		}, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			held := retirementObject(t, clean, legacy)
			current := held.DeepCopy()
			tc.change(current)
			g := newRig(t, []k8sruntime.Object{held}, withoutController(), withOptions(func(o *Options) {
				o.RetireProjectRulesConfigMap = retirementTestConfigMap
			}))
			g.clearActions()
			injected := false
			var patchAttempts int
			g.dyn.PrependReactor("*", "sandboxes", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
				if a.GetVerb() == "patch" {
					patchAttempts++
				}
				if a.GetVerb() == tc.verb && !injected {
					injected = true
					if err := g.dyn.Tracker().Update(sandboxGVR, current.DeepCopy(), testNamespace); err != nil {
						return true, nil, err
					}
				}
				return false, nil, nil
			})
			if err := g.r.ReconcileOrphans(g.ctx, nil, 0); err != nil {
				t.Fatal(err)
			}
			if !injected || patchAttempts != tc.wantWrites || len(g.writes()) != tc.wantWrites {
				t.Fatalf("race injected = %t, patch attempts = %d, writes = %v; want injected and %d patch attempts only",
					injected, patchAttempts, g.writes(), tc.wantWrites)
			}
			got := retirementRead(t, g, clean.Name)
			want := current
			if tc.migrates {
				want = retirementObject(t, clean, clean.Spec.PodTemplate.Spec)
				got.SetGeneration(want.GetGeneration())
				got.SetResourceVersion(want.GetResourceVersion())
			}
			if !reflect.DeepEqual(got.Object, want.Object) {
				t.Errorf("Sandbox changed beyond the expected result of the race: got %v, want %v", got.Object, want.Object)
			}
		})
	}
}
