package sandbox

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

func TestALaunchThatReplacesALivePodSendsItsLaunchersNoWorkspaceRead(t *testing.T) {
	t.Parallel()
	var took tookLaunches
	g := newRig(t, nil, withWorkspaceRead(oneCommitRead))
	loc := g.spawn(workerSpec(t))
	reviewer := g.spawn(testSpec(t, otherToken, claim.RoleReviewer, testTree))
	if reviewer.Sandbox.PodUID != loc.Sandbox.PodUID {
		t.Fatal("the reviewer did not start alongside the tester")
	}
	r2 := restartedOver(t, g, loc, func(o *Options) {
		moveStream(o)
		o.LaunchTook = took.record
	})
	g.connectRunning(otherToken, reviewer.Sandbox.Generation)
	fresh := resumeTester(t, g, r2, loc)
	if fresh.Sandbox.PodUID == loc.Sandbox.PodUID {
		t.Fatalf("Resume kept the pod %s, whose launchers dial a stream this daemon does not serve", loc.Sandbox.PodUID)
	}
	if taken := took.all(); len(taken) != 1 || taken[0].PodUID != loc.Sandbox.PodUID {
		t.Fatalf("the daemon was handed %+v, want the one replacement of pod %s that this launch made", taken, loc.Sandbox.PodUID)
	}
	if reads := g.workspaceReadsSent(); len(reads) != 0 {
		t.Fatalf("the launch that replaced pod %s sent %d workspace reads to launchers, want none: %+v", loc.Sandbox.PodUID, len(reads), reads)
	}
}
