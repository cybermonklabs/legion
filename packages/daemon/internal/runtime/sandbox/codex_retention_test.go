package sandbox

import (
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
)

func TestScopedDiskRemainsWhenRecoveryRefusesItsShape(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		size string
	}{
		{name: "compatible", size: "10Gi"},
		{name: "incompatible", size: "20Gi"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spec := rootSpec(t)
			spec.KeepIssueVolume = true
			name := SandboxName(spec.Claim)
			held := sandboxObject(t, name, "sandbox-with-retained-volume", modeSuspended, claimLabels(spec.Role))
			held = withKeptTemplate(t, held, true, func(disk *corev1.PersistentVolumeClaimSpec) {
				disk.Resources.Requests[corev1.ResourceStorage] = resource.MustParse("10Gi")
			})
			s, err := decodeSandbox(held)
			if err != nil {
				t.Fatal(err)
			}
			template := &s.Spec.VolumeClaimTemplates[0]
			template.Metadata.Labels[labelScopedVolume] = "true"
			held, err = encodeSandbox(*s)
			if err != nil {
				t.Fatal(err)
			}
			pvc := &corev1.PersistentVolumeClaim{
				ObjectMeta: metav1.ObjectMeta{
					Name: IssueClaimName(spec.Claim), Namespace: testNamespace, UID: "original-scoped-pvc",
					Labels: template.Metadata.Labels,
					OwnerReferences: []metav1.OwnerReference{{
						APIVersion: held.GetAPIVersion(), Kind: held.GetKind(), Name: name,
						UID: held.GetUID(), Controller: new(true), BlockOwnerDeletion: new(true),
					}},
				},
				Spec: *template.Spec.DeepCopy(),
				Status: corev1.PersistentVolumeClaimStatus{
					Phase:    corev1.ClaimBound,
					Capacity: corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("10Gi")},
				},
			}
			pvc.Spec.VolumeName = "original-scoped-disk"
			g := newRig(t, []k8sruntime.Object{held, pvc}, withoutController(), withOptions(func(o *Options) {
				scopedCodexOptions(o)
				o.IssueVolume = resource.MustParse(tc.size)
			}))
			if pod, read := g.r.IssuePod(spec.Issue); !read || pod != "" {
				t.Fatalf("fixture issue pod: uid=%q, read=%t, want a confirmed missing pod", pod, read)
			}
			if tc.name == "incompatible" {
				g.clearActions()
				if _, err := g.r.Spawn(g.ctx, spec); err == nil || !strings.Contains(err.Error(), "the configured disk cannot reuse its existing claim") {
					t.Fatalf("recover against the changed disk size: %v, want the scoped disk shape refusal", err)
				}
				if writes := g.writes(); len(writes) != 0 {
					t.Fatalf("the refused recovery wrote Kubernetes resources: %v", writes)
				}
			}
			got, err := g.kube.CoreV1().PersistentVolumeClaims(testNamespace).Get(g.ctx, pvc.Name, metav1.GetOptions{})
			if err != nil {
				t.Fatalf("read the original persistent volume claim after recovery: %v", err)
			}
			if got.UID != pvc.UID || got.Spec.VolumeName != pvc.Spec.VolumeName || got.Status.Phase != corev1.ClaimBound {
				t.Fatalf("recovery changed the persistent volume claim: uid=%s, disk=%s, phase=%s", got.UID, got.Spec.VolumeName, got.Status.Phase)
			}
			opened := held.GetCreationTimestamp().Add(time.Second)
			if !g.r.IssueKeepsVolume(spec.Issue, opened) {
				t.Errorf("IssueKeepsVolume = false with bound claim %s still present at configured size %s", got.UID, tc.size)
			}
			recovery := g.r.IssueVolumeRecovery(spec.Issue, opened)
			if !recovery.Kept {
				t.Errorf("volume recovery does not report that the original claim is kept: %+v", recovery)
			}
			if tc.name == "incompatible" {
				if !strings.Contains(recovery.BlockedBy, "size") {
					t.Errorf("volume recovery does not report the incompatible size: %+v", recovery)
				}
			} else if recovery.BlockedBy != "" {
				t.Errorf("compatible volume recovery is blocked: %+v", recovery)
			}
			if got, want := g.r.keepsIssueVolume(held, opened), tc.name == "compatible"; got != want {
				t.Errorf("checkout reuse volume check = %t, want %t", got, want)
			}
		})
	}
}
