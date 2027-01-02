package daemon

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// The owner's retro names the root architect's claim under the implementer's role: the retro's role is
// record.PlaceRole of the retro, and its claim is record.OwnerClaim (workflow's retro start). Where that claim failed
// with a failure budget spent, the retro's start launches nothing, because the outbox reads the claim and not the
// row's role, and it tells the workflow core that the start it owed is done, as every start the outbox finishes
// without a launch does. It also does none of the steps a launch needs first, so it never reopens the tree for the
// retro. The control is the same start for a root architect whose claim failed with no budget spent: it reopens the
// tree and launches the architect, so the start reaches the reopen and the launch.
func TestAnOwnersRetroStartLaunchesNoRootArchitectWhoseClaimRanOut(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		failure string
		// launches reports whether the retro's start launches the architect.
		launches bool
	}{
		{name: "a claim whose launch failures ran out", failure: "launch failures ran out: the runtime refuses this launch"},
		{name: "control: a claim that failed with no budget spent", failure: "the pod was evicted", launches: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := checkRoot()
			r := newRetroOutboxRig(t, []record.Issue{root})
			architect := mustClaimToken(t, root.Key, claim.RoleArchitect)
			machine, _, err := createPinnedForTest(t, r.sup, r.ctx, supervise.Claim{Token: architect, Project: "legion", Tree: root.Tree,
				TreeEpoch: 1, Issue: root.Key, Role: claim.RoleArchitect, Generation: 3, State: supervise.StateFailed,
				Session: retroAgentSession, SessionFile: sessionFileOf(retroAgentSession), Failure: tc.failure, FailureCause: supervise.CauseDied})
			if err != nil {
				t.Fatalf("record the failed architect of %s: %v", root.Key, err)
			}
			r.sup.deps.Conns.(*fake.Conns).Register(architect, fake.NewConn())
			run := r.openRetroAfterClose(root, architect)
			reopened := false
			r.runner.trees = &reopenHook{outboxTrees: r.runner.trees, hook: func() { reopened = true }}
			var told []core.EffectID
			r.runner.owedDelivered = func(_ context.Context, issue string, id core.EffectID, _ time.Time) error {
				if issue == root.Key {
					told = append(told, id)
				}
				return nil
			}
			row := mustOutboxRow(t, root.Key, record.SuperviseRequest{Op: "start", Tree: root.Tree, Role: claim.RoleImplementer,
				Claim: architect, Generation: root.Generation, RetroRun: run, Task: retroTaskLine(root), OwedEffect: 41}, time.Now())
			row.ID = 74

			err = r.runner.execute(r.ctx, row)
			var launches int
			for _, call := range r.rt.Calls() {
				if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim == architect {
					launches++
				}
			}
			got := machine.Claim()
			if tc.launches {
				if err != nil || launches == 0 {
					t.Fatalf("control: the owner's retro start of %s's architect, failed with %q, returned %v and launched it %d times, "+
						"want it launched", root.Key, tc.failure, err, launches)
				}
				if !reopened {
					t.Fatalf("control: the owner's retro start of %s's architect, failed with %q, never reopened the tree for the retro, "+
						"want the tree reopened before the launch", root.Key, tc.failure)
				}
				return
			}
			if reopened {
				t.Errorf("the owner's retro start of %s's architect, failed with %q, reopened the tree for the retro; "+
					"want no reopen, since the start does none of the steps a launch needs first", root.Key, tc.failure)
			}
			if err != nil || launches != 0 || got.State != supervise.StateFailed || got.Generation != 3 {
				t.Fatalf("the owner's retro start of %s's architect, failed with %q at generation 3, returned %v, launched it %d times, "+
					"and left its claim %s at generation %d; want no launch and the claim failed at generation 3",
					root.Key, tc.failure, err, launches, got.State, got.Generation)
			}
			if !slices.Equal(told, []core.EffectID{41}) {
				t.Errorf("the owner's retro start of %s's architect finished and told the workflow core of the owed effects %v, want [41]",
					root.Key, told)
			}
		})
	}
}
