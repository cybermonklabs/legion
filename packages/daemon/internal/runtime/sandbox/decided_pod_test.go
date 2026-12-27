package sandbox

import (
	"context"
	"errors"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

func actStateOf(t *testing.T, g *rig, r *Runtime, issue, pod string) runtime.ActState {
	t.Helper()
	state := runtime.ActUncertain
	if err := r.ReadAct(g.ctx, issue, runtime.PodAct(pod), func(_ context.Context, read runtime.ActState) error {
		state = read
		return nil
	}); err != nil {
		t.Fatalf("ReadAct over pod %s: %v", pod, err)
	}
	return state
}

func wantReadAsDecided(t *testing.T, g *rig, r *Runtime, loc runtime.Locator, what string) {
	t.Helper()
	pod := loc.Sandbox.PodUID
	if state := actStateOf(t, g, r, testTree, pod); state != runtime.ActMade {
		t.Errorf("ReadAct over the pod %s = %v, want the act made: the decision is the act, so a member's hold stands until the eviction", what, state)
	}
	if _, err := r.PodDrift(g.ctx, runtime.Known{Claim: loc.Claim, Locator: &loc}); !errors.Is(err, runtime.ErrPodDecided) {
		t.Errorf("PodDrift over the pod %s = %v, want it read as decided and still running: neither drift a round opens over nor a pod that is gone", what, err)
	}
	if _, err := r.IssuePodDrift(g.ctx, testTree, pod, []claim.Role{claim.RoleTester}); !errors.Is(err, runtime.ErrPodDecided) {
		t.Errorf("IssuePodDrift over the pod %s = %v, want it read as decided and still running", what, err)
	}
	if _, err := r.PodSlotsDrift(g.ctx, testTree, pod); !errors.Is(err, runtime.ErrPodDecided) {
		t.Errorf("PodSlotsDrift over the pod %s = %v, want it read as decided and still running", what, err)
	}
	if _, err := r.PodSlotsDrift(g.ctx, testTree, "uid-no-pod-of-this-sandbox"); err != nil {
		t.Errorf("PodSlotsDrift over another uid than the decided pod's = %v, want nothing: the answer binds to the pod the caller names", err)
	}
}

func TestARoundsDecidedPodIsReadAsDecidedAndStillRunning(t *testing.T) {
	t.Parallel()
	g, r2, loc := roundOverDriftedPod(t)
	name, recorded := loc.Sandbox.Name, loc.Sandbox.PodUID
	g.eventually("the store to hold the round's decision", func() bool {
		s, err := r2.storedSandbox(name)
		return err == nil && s != nil && s.Annotations[roundDisplacedAnnotation] == recorded
	})
	if pod := g.pod(name); pod == nil || string(pod.UID) != recorded || pod.DeletionTimestamp != nil {
		t.Fatalf("after the round's decision the pod is %+v, want %s standing: this case proves nothing otherwise", pod, recorded)
	}
	wantReadAsDecided(t, g, r2, loc, "an update round decided to replace")
	if held, read := r2.IssuePod(testTree); !read || held != recorded {
		t.Errorf("IssuePod after the round's decision = %q, read %t; want the pod it decided to replace, %s, which stands until the launch evicts it", held, read, recorded)
	}
}

func TestADecisionIsReadAfterARestartFromTheSandboxAlone(t *testing.T) {
	t.Parallel()
	g, r2, loc := roundOverDriftedPod(t)
	name, recorded := loc.Sandbox.Name, loc.Sandbox.PodUID
	g.eventually("the store to hold the round's decision", func() bool {
		s, err := r2.storedSandbox(name)
		return err == nil && s != nil && s.Annotations[roundDisplacedAnnotation] == recorded
	})
	r3 := secondRuntime(t, g, func(o *Options) { o.Image = nextImage })()
	g.eventually("the restarted runtime's store to hold the Sandbox and its pod", func() bool {
		s, err := r3.storedSandbox(name)
		return err == nil && s != nil && s.Annotations[roundDisplacedAnnotation] == recorded && r3.storedPod(name) != nil
	})
	if _, err := r3.IssuePodDrift(g.ctx, testTree, recorded, []claim.Role{claim.RoleTester}); !errors.Is(err, runtime.ErrPodDecided) {
		t.Fatalf("the restarted runtime reads the decided pod as %v, want it decided from the Sandbox's own annotations, which are all it holds", err)
	}
	if state := actStateOf(t, g, r3, testTree, recorded); state != runtime.ActMade {
		t.Fatalf("the restarted runtime reads the act over the decided pod as %v, want the act made", state)
	}
	if _, err := r3.IssuePodDrift(g.ctx, testTree, "uid-another-pod", []claim.Role{claim.RoleTester}); !errors.Is(err, runtime.ErrPodGone) {
		t.Fatalf("the restarted runtime reads another uid than the decided pod's as %v, want it gone: the answer binds to the recorded pod", err)
	}
}

func TestALaunchsDecidedPodIsReadAsDecidedAndStillRunning(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	loc := g.spawn(workerSpec(t))
	name, recorded := loc.Sandbox.Name, loc.Sandbox.PodUID
	if _, err := g.r.recordEnding(g.ctx, g.sandbox(name), g.pod(name), true, launchReplacement, ""); err != nil {
		t.Fatalf("record a launch's decision over the pod it replaces: %v", err)
	}
	g.eventually("the store to hold the launch's decision", func() bool {
		s, err := g.r.storedSandbox(name)
		return err == nil && s != nil && s.Annotations[displacedAnnotation] == recorded
	})
	if s, _ := g.r.storedSandbox(name); s.Annotations[roundDisplacedAnnotation] != "" {
		t.Fatalf("the launch's decision carries an update round's mark, so this case does not cover a launch's own decision: %v", s.Annotations)
	}
	if pod := g.pod(name); pod == nil || string(pod.UID) != recorded || pod.DeletionTimestamp != nil {
		t.Fatalf("after the launch's decision the pod is %+v, want %s standing: this case proves nothing otherwise", pod, recorded)
	}
	wantReadAsDecided(t, g, g.r, loc, "a launch decided to replace, whose eviction has not landed")
}
