package workflow

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/pods"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
)

// The window's new check run settles the same head again. Its success wakes the
// released merger through the existing settlement path, and its failure records
// no backward move. Returning early from wakeOnSettlement for merging must fail
// the success row.
func TestWindowSuccessWakesTheMerger(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		wasFailing bool
		failing    bool
	}{
		{name: "the window clears a held head", wasFailing: true},
		{name: "the window holds a head without sending it back", failing: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newWakeRig(t)
			setWakeIssuePhase(t, rig.pool, phase.Merging)
			settled := func(generation int64, failing bool) intake.PullRequestChecks {
				fact := laterSettlement("head1", generation)
				fact.CheckRuns = []record.AttemptRun{{Name: "merge-window", ID: generation, Conclusion: record.RunSucceeded}}
				if failing {
					fact.CheckRuns[0].Conclusion = record.RunFailed
					fact.Failing = []string{"merge-window"}
				}
				return fact
			}
			rig.apply("before-window-change", settled(1, tc.wasFailing))
			seedReleasedClaim(t, rig.pool, claim.RoleMerger, "session-merger")

			// Read the role wakeOnSettlement returns without committing its wake.
			// The real intake application below must owe the same start exactly once.
			fact := settled(2, tc.failing)
			var woken []claim.Token
			rollback := errors.New("read wake without committing")
			err := store.Transact(t.Context(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
				var err error
				woken, err = rig.engine.wakeOnSettlement(ctx, tx, fact)
				if err != nil {
					return err
				}
				return rollback
			})
			if !errors.Is(err, rollback) {
				t.Fatalf("read the settlement's woken role: %v", err)
			}
			if merger := wakeToken(t, claim.RoleMerger); !slices.Equal(woken, []claim.Token{merger}) {
				t.Fatalf("wakeOnSettlement returned %q, want the merger's claim %s alone", woken, merger)
			}

			rig.apply("window-change", fact)
			oneWake(t, rig.pool, claim.RoleMerger, pods.WakeChecks, "head1")
			assertPhase(t, rig.pool, phase.Merging)
			if pr := recordedPR(t, rig.pool, "LEGION-208"); pr.CheckedHead != "head1" || slices.Contains(pr.Failing, "merge-window") != tc.failing {
				t.Fatalf("the head's recorded settlement = %+v, want merge-window failing %t at head1", pr, tc.failing)
			}
			assertOutboxCount(t, rig.pool, "dispatch_status", 0)
		})
	}
}
