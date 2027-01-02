package sandbox

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// TestATaskProcessSearchFindsNoneInAPodWhoseContainersNeverStarted searches for a task's process whose launcher never
// reported. Where the node never started the pod's containers and the start bound has passed, no process runs there.
// Inside the bound, and for a launcher that ran and lost its connection, the search still refuses.
func TestATaskProcessSearchFindsNoneInAPodWhoseContainersNeverStarted(t *testing.T) {
	t.Parallel()
	const boot = 120 * time.Second
	unstartedFor := func(t *testing.T, aged time.Duration, wantStuck bool) (*rig, runtime.SpawnSpec) {
		t.Helper()
		g := newRig(t, nil, withOptions(func(o *Options) { o.BootTimeout = boot }))
		g.autoStart.Store(false)
		spec := childSpec(t)
		name := SandboxName(spec.Claim)
		awaitingItsRoleLauncher(t, g, spec)
		unstarted := g.pod(name)
		g.update(unstarted, notReadyToStart(unstarted.CreationTimestamp.Time))
		g.eventually("the store to see the pod on its node, not ready to start its containers", func() bool {
			pod := g.r.storedPod(name)
			return pod != nil && pod.Spec.NodeName == unstartedNode
		})
		g.advance(aged)
		s := g.sandbox(name)
		if bound := g.r.startBound(s); bound != boot {
			t.Fatalf("the start bound of the child's Sandbox = %s, want the boot timeout %s", bound, boot)
		}
		if _, _, stuck := neverStarted(g.pod(name), g.r.now(), g.r.startBound(s)); stuck != wantStuck {
			t.Fatalf("neverStarted %s after the pod's creation = %t, want %t", aged, stuck, wantStuck)
		}
		return g, spec
	}
	silent := func(t *testing.T, g *rig, spec runtime.SpawnSpec, what string) {
		t.Helper()
		loc, found, err := g.r.FindTaskProcess(g.ctx, spec.Claim, spec.Generation)
		if err == nil || found || !strings.Contains(err.Error(), "has not reported its process") {
			t.Fatalf("the search for the process %s = %+v, %t, %v; want the refusal a silent launcher gives", what, loc.Sandbox, found, err)
		}
	}

	t.Run("a pod whose node never started its containers, older than its start bound", func(t *testing.T) {
		t.Parallel()
		g, spec := unstartedFor(t, 3*time.Minute, true)
		loc, found, err := g.r.FindTaskProcess(g.ctx, spec.Claim, spec.Generation)
		if err != nil || found {
			t.Fatalf("the search for the process in a pod whose containers never started = %+v, %t, %v; want none and no error", loc.Sandbox, found, err)
		}
	})
	t.Run("MUSTPASS: the same pod inside its start bound", func(t *testing.T) {
		t.Parallel()
		g, spec := unstartedFor(t, 30*time.Second, false)
		silent(t, g, spec, "in a pod inside its start bound")
	})
	t.Run("MUSTPASS: a launcher that ran and lost its connection", func(t *testing.T) {
		t.Parallel()
		g := newRig(t, nil)
		spec := workerSpec(t)
		loc := g.spawn(spec)
		dropLauncher(t, g, workerToken)
		g.eventually("the runtime to lose the launcher's connection", func() bool {
			_, connected := g.r.launchers.State(spec.Claim, loc.Sandbox.PodUID)
			return !connected
		})
		silent(t, g, spec, "of a launcher that lost its connection")
	})
}
