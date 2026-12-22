package store

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// The automatic launch the machine admits for the task of a tree's open run keeps that task's role
// and entry with it (supervise's openRunTask, admitForOpenRun): the claim stores the start fence
// under the automatic launch's identity, its launch generation (startFenceRecord), so a restart's
// read of the claim and the launch gate's read (AdmitTry) hold the launch to that exact run. A
// launch pair an older binary writes over it — its next try's generation, with the column left as
// it stood — inherits nothing.
//
// The negative control is the fence stored for workflow rows alone (fenceBound without its
// automatic term): the restored claim and the gate's read then hold no role and no entry.
func TestAnAutomaticLaunchKeepsTheRoleAndEntryOfItsWork(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := migratedStore(t)
	c := tmuxClaim("legion-LEGION-209-implementer")
	c.State, c.Locator, c.LaunchFrom = supervise.StateLaunching, nil, supervise.AutomaticLaunch()
	c.Start = supervise.StartWork{Phase: phase.Implementing, Generation: 2, PlanTask: "a",
		Fence: supervise.StartFence{Role: claim.RoleImplementer, Entry: 3}}
	if _, err := st.PutClaim(ctx, c); err != nil {
		t.Fatalf("record the automatic launch of the open run's task: %v", err)
	}
	reads := func(when string, want supervise.StartWork) {
		t.Helper()
		got, found, err := st.ReadClaim(ctx, c.Token)
		if err != nil || !found || got.Start != want || got.LaunchFrom != c.LaunchFrom {
			t.Fatalf("restore %s %s: found %t, work %+v, launch %+v, error %v; want work %+v and launch %+v",
				c.Token, when, found, got.Start, got.LaunchFrom, err, want, c.LaunchFrom)
		}
		facts, err := st.AdmitTry(ctx, c.Token)
		if err != nil || facts.Start != want || facts.LaunchFrom != c.LaunchFrom {
			t.Fatalf("read %s at launch %s: work %+v, launch %+v, error %v; want work %+v and launch %+v",
				c.Token, when, facts.Start, facts.LaunchFrom, err, want, c.LaunchFrom)
		}
	}
	reads("as written", c.Start)

	// An older binary's next try writes the launch's next generation and leaves the column alone.
	if _, err := st.Pool().Exec(ctx, `update claims set generation = generation + 1 where token = $1`, string(c.Token)); err != nil {
		t.Fatalf("write the next try as an older binary does: %v", err)
	}
	unfenced := c.Start
	unfenced.Fence = supervise.StartFence{}
	reads("after an older binary's next try", unfenced)
}
