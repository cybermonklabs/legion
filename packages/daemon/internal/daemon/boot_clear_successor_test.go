package daemon

import (
	"context"
	"errors"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
)

type successorBoundDuringBootLookup struct {
	*fake.Runtime
	take       func()
	calls      int
	generation uint64
}

func (r *successorBoundDuringBootLookup) FindTaskProcess(ctx context.Context, token claim.Token, generation uint64) (runtime.Locator, bool, error) {
	r.calls++
	r.generation = generation
	if r.calls == 1 && r.take != nil {
		r.take()
	}
	return r.Runtime.FindTaskProcess(ctx, token, generation)
}

func TestBootLeavesTheUnstartedLaunchASuccessorBoundDuringItsProcessLookup(t *testing.T) {
	t.Parallel()
	f := newSecondDeathRepair(t)
	f.rig.rt.ScriptResume(fake.SpawnResult{Err: runtime.ErrSessionFileMissing})
	refused := errors.New("Dispatch refused the confirmation the fresh fallback asks for")
	f.client.refuse[3] = map[int]error{3: refused}
	spawns := f.spawns()
	if err := f.w.launchSelectedTask(f.ctx, f.snapshot, f.slot); !errors.Is(err, refused) {
		t.Fatalf("reserve launch three and reach the fallback's refused confirmation: %v, want %v", err, refused)
	}
	bound, stale := f.latest(), f.persisted()
	if bound.Launch != 3 || bound.ProcessGeneration != stale.Generation || bound.ProcessLocator != nil ||
		bound.Session != "" || bound.EndedAt != nil {
		t.Fatalf("after the fallback's refusal launch=%+v claim generation=%d, want the unstarted third reservation bound to that generation",
			bound, stale.Generation)
	}

	hook := &successorBoundDuringBootLookup{Runtime: f.rig.rt}
	hook.take = func() { f.reconcile("the repair that binds the successor while the boot looks up its process") }
	boot := supervision{supervisor: f.rig.sup, runtime: hook}
	exact, err := boot.recoverUnfinishedTaskProcess(f.ctx, f.m, true)

	if !exact || err != nil {
		t.Fatalf("the boot of the claim whose launch moved on answered exact=%t %v, want it to leave that launch as it stands", exact, err)
	}
	if hook.calls != 1 || hook.generation != stale.Generation {
		t.Fatalf("the boot made %d process lookups, the last at generation %d, want one at %d", hook.calls, hook.generation, stale.Generation)
	}
	third, after := f.latest(), f.persisted()
	if third.Launch != bound.Launch || third.BindingID != bound.BindingID || third.ProcessGeneration != bound.ProcessGeneration+1 ||
		third.ProcessLocator == nil || third.EndedAt != nil || after.Generation != third.ProcessGeneration ||
		after.Locator == nil || f.spawns() != spawns+1 {
		t.Fatalf("after the boot launch=%+v claim generation=%d locator=%v spawns=%d, want the successor's binding at generation %d kept with its started process",
			third, after.Generation, after.Locator, f.spawns()-spawns, bound.ProcessGeneration+1)
	}
}
