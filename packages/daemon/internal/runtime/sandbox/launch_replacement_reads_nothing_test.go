package sandbox

import (
	"testing"
)

func TestALaunchThatReplacesALivePodSendsItsLaunchersNoWorkspaceRead(t *testing.T) {
	t.Parallel()
	var took tookLaunches
	g := newRig(t, nil, withWorkspaceRead(oneCommitRead))
	loc := g.spawn(workerSpec(t))
	r2 := restartedOver(t, g, loc, func(o *Options) {
		moveStream(o)
		o.LaunchTook = took.record
	})
	g.connectRunning(otherToken, 1)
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
