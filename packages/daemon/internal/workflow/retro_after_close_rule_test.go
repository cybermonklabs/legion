package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The slot rules of the recorded windows came from releases before cybermonklabs/legion#5630
// (record.SlotRule.RetroAfterClose off), which closed every claim of an issue at its close, so a
// close under them owes no retro after it and keeps none for its agent. A child whose run started
// and had no retro, closed by its owning architect's done or by a person's, and a root after its
// first phase closed by a person's done, each close under such a rule as a close that owes no retro
// does: nothing starts a retro or its bound, the implementer is stopped, the pod is suspended, and
// the run's record opens no retro after the close. Under the daemon's own rule the same close owes
// the run its retro and starts it (assertRetroOwed), so the rig itself reaches the retro.
func TestARecordedRuleOpensNoRetroAfterAClose(t *testing.T) {
	t.Parallel()
	closes := []struct {
		name string
		key  string
		run  uint64
		// root says whether key is the tree's root, which lingers at its close.
		root  bool
		setup func(t *testing.T, r *retroRig)
		close func(t *testing.T, r *retroRig)
	}{
		{name: "a child in implementing, its owning architect's done", key: "LEGION-209", run: 3,
			setup: func(t *testing.T, r *retroRig) {
				r.root(t, phase.Implementing)
				r.member(t, "LEGION-209", "LEGION-208", phase.Admitted, 43)
				r.runTo(t, "LEGION-209", phase.Implementing)
				r.seedOwner(t)
			},
			close: func(t *testing.T, r *retroRig) { r.owner(t, "LEGION-209", "done") }},
		{name: "a child in testing, a person's done", key: "LEGION-209", run: 3,
			setup: func(t *testing.T, r *retroRig) {
				r.root(t, phase.Implementing)
				r.member(t, "LEGION-209", "LEGION-208", phase.Admitted, 43)
				r.runTo(t, "LEGION-209", phase.Testing)
			},
			close: func(t *testing.T, r *retroRig) { r.person(t, "LEGION-209", "done") }},
		{name: "a running root after its first phase, a person's done", key: "LEGION-208", run: 1, root: true,
			setup: func(t *testing.T, r *retroRig) {
				r.root(t, phase.Admitted)
				r.runTo(t, "LEGION-208", phase.Implementing)
			},
			close: func(t *testing.T, r *retroRig) { r.person(t, "LEGION-208", "done") }},
	}
	for _, name := range []string{"legion-v20.42.5", "legion-v19.57.3", "legion-v22.14.1", "main"} {
		rule, ok := record.SlotRuleNamed(name)
		if !ok {
			t.Fatalf("no slot rule is named %q", name)
		}
		for _, c := range closes {
			t.Run(name+"/"+c.name, func(t *testing.T) {
				t.Parallel()
				r := newRetroRigUnder(t, rule)
				c.setup(t, r)
				mark := r.mark(t)
				c.close(t, r)
				if c.root {
					lingering(t, r.pool, c.key)
				} else {
					issueStandsIn(t, r.pool, c.key, phase.Done)
				}
				if rule.RetroAfterClose {
					assertRetroOwed(t, r.pool, c.key, c.run, mark)
					return
				}
				assertNoRetroQueued(t, r.pool, c.key, mark)
				assertClosedAsToday(t, r.pool, c.key, mark, 1, 1)
				if row, found := runRetroOf(t, r.pool, c.key, c.run); !found || row.openedAt != nil {
					t.Fatalf("the run_retros row of %s run %d under %s = %+v (found %t), want the run recorded as started and no retro after its close",
						c.key, c.run, name, row, found)
				}
			})
		}
	}
}
