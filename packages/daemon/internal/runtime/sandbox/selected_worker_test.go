package sandbox

import (
	"slices"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// TestAnIssueLabelAloneSelectsNoPodTheRuntimeDidNotAdopt holds the rule that the runtime selects
// the issue's own worker and no other pod: the Sandbox this runtime adopted for the issue, and the
// pod that Sandbox owns. A warm pod of the pool whose pod carries the issue's label, which this
// runtime never adopted for that issue, is selected by no path that reaches an eviction.
func TestAnIssueLabelAloneSelectsNoPodTheRuntimeDidNotAdopt(t *testing.T) {
	t.Parallel()
	g := newWarmRig(t, 2)
	ready := g.awaitReadyGuests(2)
	loc := g.spawn(rootSpec(t))
	adopted := loc.Sandbox.Name
	at := slices.IndexFunc(ready, func(s *sandbox) bool { return s.Name != adopted })
	if at < 0 || !slices.ContainsFunc(ready, func(s *sandbox) bool { return s.Name == adopted }) {
		t.Fatalf("the root's launch runs in %s, want one of the warm pods %s and %s", adopted, ready[0].Name, ready[1].Name)
	}
	other := ready[at]
	labelled := g.pod(other.Name)
	if labelled == nil {
		t.Fatalf("the warm pod %s has no pod", other.Name)
	}
	g.update(labelled, func(p *corev1.Pod) {
		if p.Labels == nil {
			p.Labels = map[string]string{}
		}
		p.Labels[labelIssue] = testTree
	})
	g.eventually("the store to hold the label on the warm pod this runtime never adopted", func() bool {
		pod := g.r.storedPod(other.Name)
		return pod != nil && pod.Labels[labelIssue] == testTree
	})
	if s := g.sandbox(other.Name); s.Labels[labelIssue] != "" {
		t.Fatalf("the warm pod's Sandbox %s carries issue label %q, so the pod's label is not the only one: this case proves nothing", other.Name, s.Labels[labelIssue])
	}

	name, err := g.r.issueSandbox(testTree)
	if err != nil || name != adopted {
		t.Fatalf("the Sandbox of %s = %q (%v), want the warm pod this runtime adopted, %s", testTree, name, err, adopted)
	}
	if held := g.r.sandboxOf(rootToken); held != adopted {
		t.Fatalf("the Sandbox of the root's claim = %q, want %s: a launch reads no pod label", held, adopted)
	}
	if pod, read := g.r.IssuePod(testTree); !read || pod != loc.Sandbox.PodUID {
		t.Fatalf("IssuePod of %s = %q, read %t; want the adopted pod %s", testTree, pod, read, loc.Sandbox.PodUID)
	}

	g.clearActions()
	if _, err := g.r.EvictIssuePod(g.ctx, testTree, runtime.PodIdentity{Name: other.Name, UID: string(labelled.UID)}); err == nil {
		t.Fatalf("the eviction of the warm pod %s, which this runtime never adopted for %s, was not refused", other.Name, testTree)
	}
	if mark, err := g.r.ReplaceIssuePod(g.ctx, testTree, string(labelled.UID), stillDue); err != nil || mark != runtime.PodGone {
		t.Fatalf("the round over the warm pod %s = %v (%v), want it found no such pod of the issue", other.Name, mark, err)
	}
	if evicted := evictionsOf(g); len(evicted) > 0 {
		t.Fatalf("the eviction and the round over the labelled warm pod asked to evict %v, want nothing", evicted)
	}
	if named := g.sandbox(other.Name).Annotations[displacedAnnotation]; named != "" {
		t.Fatalf("the round named %q as the pod it replaces on the warm pod's Sandbox, want nothing written", named)
	}

	g.clearActions()
	if _, err := g.r.EvictIssuePod(g.ctx, testTree, runtime.PodIdentity{Name: adopted, UID: loc.Sandbox.PodUID}); err != nil {
		t.Fatalf("control: the eviction of the pod this runtime adopted for %s: %v", testTree, err)
	}
	if evicted := evictionsOf(g); !slices.Equal(evicted, []types.UID{types.UID(loc.Sandbox.PodUID)}) {
		t.Fatalf("control: the eviction of the adopted pod asked to evict %v, want exactly %s; this test cannot fail if no eviction reaches the API", evicted, loc.Sandbox.PodUID)
	}
}

// TestARestartedRuntimeStillSelectsTheWarmPodItAdopted holds the rule past a restart, where the
// runtime's in-memory record of its adoptions is empty: the record it reads is the issue's label
// on the Sandbox, which its own adoption patch wrote, and never a label on a pod.
func TestARestartedRuntimeStillSelectsTheWarmPodItAdopted(t *testing.T) {
	t.Parallel()
	g := newWarmRig(t, 2)
	ready := g.awaitReadyGuests(2)
	loc := g.spawn(rootSpec(t))
	adopted := loc.Sandbox.Name
	at := slices.IndexFunc(ready, func(s *sandbox) bool { return s.Name != adopted })
	if at < 0 {
		t.Fatalf("the root's launch runs in %s, which is neither warm pod", adopted)
	}
	other := ready[at]
	g.update(g.pod(other.Name), func(p *corev1.Pod) {
		if p.Labels == nil {
			p.Labels = map[string]string{}
		}
		p.Labels[labelIssue] = testTree
	})
	otherPod := g.pod(other.Name).UID
	// The restarted runtime is the same daemon started again, so it keeps the same warm pool. One
	// started with no pool would delete every warm pod no issue adopted, the other one included, and
	// a refusal to evict a pod that is gone would prove nothing.
	r2 := secondRuntime(t, g, func(o *Options) { *o = g.opts })()
	r2.pool.mu.Lock()
	adoptions := len(r2.pool.adopted)
	r2.pool.mu.Unlock()
	if adoptions != 0 {
		t.Fatalf("the restarted runtime holds %d adoptions in memory, want none: this case proves nothing otherwise", adoptions)
	}
	// The store's first list holds both warm pods before start returns; this waits on the adopted one
	// alone, so a restarted runtime that deletes the other fails at the check below, not here.
	g.eventually("the restarted runtime's store to hold the warm pod it adopted", func() bool {
		held, err := r2.storedSandbox(adopted)
		return err == nil && held != nil
	})
	r2.keepWarmPool(g.ctx)
	if s := g.sandbox(other.Name); s == nil || s.DeletionTimestamp != nil {
		t.Fatalf("a pass of the restarted runtime's warm pool deleted the warm pod %s, which it should keep: the refusal below would prove nothing", other.Name)
	}
	name, err := r2.issueSandbox(testTree)
	if err != nil || name != adopted {
		t.Fatalf("the restarted runtime reads the Sandbox of %s as %q (%v), want the warm pod it adopted, %s", testTree, name, err, adopted)
	}
	g.clearActions()
	if _, err := r2.EvictIssuePod(g.ctx, testTree, runtime.PodIdentity{Name: other.Name, UID: string(otherPod)}); err == nil {
		t.Fatalf("the restarted runtime did not refuse the eviction of the warm pod %s, which no adoption of its own names", other.Name)
	}
	if evicted := evictionsOf(g); len(evicted) > 0 {
		t.Fatalf("the refused eviction asked to evict %v, want nothing", evicted)
	}
}
