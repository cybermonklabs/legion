package sandbox

import (
	"errors"
	"slices"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

func unbindRole(t *testing.T, g *rig, name string, role claim.Role) {
	t.Helper()
	if err := g.kube.Tracker().Delete(corev1.SchemeGroupVersion.WithResource("secrets"), testNamespace, roleSecretName(name, role)); err != nil {
		t.Fatal(err)
	}
}

func roundDecides(t *testing.T, g *rig, r *Runtime, issue, podUID string) {
	t.Helper()
	name, err := r.issueSandbox(issue)
	if err != nil {
		t.Fatalf("the sandbox of %s: %v", issue, err)
	}
	g.connectEveryRole(name)
	if _, err := r.ReplaceIssuePod(g.ctx, issue, podUID, stillDue); err != nil {
		t.Fatalf("the update round over pod %s: %v", podUID, err)
	}
}
func TestALaunchRefusesToEvictAPodWhoseLaunchersAreNotBoundToIt(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	architect := g.spawn(rootSpec(t))
	name, recorded := architect.Sandbox.Name, architect.Sandbox.PodUID
	unbindRole(t, g, name, claim.RoleReviewer)
	reviewer := testSpec(t, otherToken, claim.RoleReviewer, testTree)
	g.launcher(reviewer.Claim)
	g.clearActions()

	err := failedLaunch(t, g, reviewer)
	var awaiting *runtime.AwaitingPodRound
	if !errors.As(err, &awaiting) {
		t.Fatalf("the launch into a pod whose role launchers are not bound to it = %v, want it refused to wait for that pod's update round", err)
	}
	if evicted := evictionsOf(g); len(evicted) > 0 {
		t.Fatalf("the refused launch asked to evict %v, want nothing: no round decided about the pod the architect runs in", evicted)
	}
	if named := g.sandbox(name).Annotations[displacedAnnotation]; named != "" {
		t.Fatalf("the refused launch named %q as the pod it replaces, want nothing written", named)
	}
	if pod := g.pod(name); pod == nil || string(pod.UID) != recorded || pod.DeletionTimestamp != nil {
		t.Fatalf("the refused launch left the pod %+v, want the architect's %s untouched", pod, recorded)
	}

	reasons := driftReasonsOf(t, g, g.r, architect)
	if !reasons.Breaks() {
		t.Fatalf("PodDrift of the pod whose launchers are not bound to it = %+v, want a reason that replaces it: otherwise no round ever decides about it", reasons)
	}
	g.connectEveryRole(name)
	if _, err := g.r.ReplaceIssuePod(g.ctx, testTree, recorded, stillDue); err != nil {
		t.Fatalf("the update round over the pod whose launchers are not bound to it: %v", err)
	}
	spec := rootSpec(t)
	spec.Generation, spec.BootToken, spec.ResumeSessionFile = 2, "boot-root-g2", resumeSession
	next, err := g.r.Resume(g.ctx, &architect, spec)
	if err != nil {
		t.Fatalf("the launch after the round's decision: %v", err)
	}
	if evicted := evictionsOf(g); !slices.Equal(evicted, []types.UID{types.UID(recorded)}) {
		t.Fatalf("the launch after the round's decision asked to evict %v, want exactly the pod the round recorded, %s", evicted, recorded)
	}
	if next.Sandbox.PodUID == recorded {
		t.Fatalf("the architect resumed in the pod the round decided to replace, %s", recorded)
	}
}
