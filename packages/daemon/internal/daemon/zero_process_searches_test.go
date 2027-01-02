package daemon

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

type processSearches struct {
	*fake.Runtime
	searches atomic.Int64
}

func (p *processSearches) FindTaskProcess(ctx context.Context, token claim.Token, generation uint64) (runtime.Locator, bool, error) {
	p.searches.Add(1)
	return p.Runtime.FindTaskProcess(ctx, token, generation)
}

func TestAPodUpdateRoundSearchesForNoProcessOrJob(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t,
		podUpdateRole{role: claim.RoleImplementer, state: supervise.StateWorking, session: true, inPod: true, contract: api.DaemonAPIVersion()},
		podUpdateRole{role: claim.RoleTester, state: supervise.StateIdle, session: true, inPod: true, contract: api.DaemonAPIVersion()},
	)
	counted := &processSearches{Runtime: rig.rt}
	rig.s.runtime = counted
	rig.drifts(podUpdateDrift)
	for sweep := range 5 {
		if sweep > 0 {
			rig.clock.advance(time.Minute)
		}
		rig.tick()
		if sweep == 0 {
			rig.awaitRound(claim.RoleImplementer, podUpdateRound)
		}
	}
	if n := len(rig.replacements()); n != 0 {
		t.Fatalf("the pod was replaced %d times while the implementer's turn runs, so the sweeps show nothing", n)
	}
	if n := counted.searches.Load(); n != 0 {
		t.Errorf("five sweeps of the update round searched the runtime for a process %d times, want none: only the claims' own turns, tasks, waits and reports hold the pod", n)
	}
}
