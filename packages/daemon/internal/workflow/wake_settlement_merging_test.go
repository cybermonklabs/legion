package workflow

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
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
		check      string
	}{
		{name: "the window clears a held head", check: "merge-window", wasFailing: true},
		{name: "the window holds a head without sending it back", check: "merge-window", failing: true},
		{name: "the renamed window clears a held head", check: "Legion merge order", wasFailing: true},
		{name: "the renamed window holds a head without sending it back", check: "Legion merge order", failing: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newWakeRig(t)
			setWakeIssuePhase(t, rig.pool, phase.Merging)
			settled := func(generation int64, failing bool) intake.PullRequestChecks {
				fact := laterSettlement("head1", generation)
				fact.CheckRuns = []record.AttemptRun{{Name: tc.check, ID: generation, Conclusion: record.RunSucceeded}}
				if failing {
					fact.CheckRuns[0].Conclusion = record.RunFailed
					fact.Failing = []string{tc.check}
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
			pr := recordedPR(t, rig.pool, "LEGION-208")
			want := record.RunSucceeded
			if tc.failing {
				want = record.RunFailed
			}
			if pr.CheckedHead != "head1" || slices.Contains(pr.Failing, tc.check) != tc.failing ||
				len(pr.CheckRuns) != 1 || pr.CheckRuns[0].Name != tc.check || pr.CheckRuns[0].Conclusion != want {
				t.Fatalf("the head's recorded settlement = %+v, want %s at head1 with conclusion %s", pr, tc.check, want)
			}
			assertOutboxCount(t, rig.pool, "dispatch_status", 0)
		})
	}
}

func TestAMarkedRunsConclusionChangeWakesTheMerger(t *testing.T) {
	t.Parallel()
	const name = "Dispatch verification"
	rig := newWakeRigForPR(t, nil, 70)
	setWakeIssuePhase(t, rig.pool, phase.Merging)
	fact := laterSettlement("head1", 1)
	fact.Number = 70
	fact.CheckRuns = append(fact.CheckRuns, record.AttemptRun{
		Name: name, ID: 10, InNoGroup: true,
	})
	rig.apply("first-verification-settlement", fact)
	seedReleasedClaim(t, rig.pool, claim.RoleMerger, "session-merger")

	fact.Generation++
	fact.CheckRuns[1].Conclusion, fact.CheckRuns[1].GitHubConclusion = record.RunFailed, "failure"
	// A newly seen skipped job alone would not wake the merger. The new conclusion of the
	// existing verification run is what makes this settlement worth waking for.
	fact.CheckRuns = append(fact.CheckRuns, record.AttemptRun{
		Name: "skipped-job", ID: 11, Conclusion: record.RunSkipped, GitHubConclusion: "skipped",
	})
	rig.apply("updated-verification-settlement", fact)
	oneWake(t, rig.pool, claim.RoleMerger, pods.WakeChecks, "head1")
	assertPhase(t, rig.pool, phase.Merging)
	pr := recordedPR(t, rig.pool, "LEGION-208")
	marked := slices.IndexFunc(pr.CheckRuns, func(run record.AttemptRun) bool { return run.Name == name })
	if pr.Number != 70 || marked < 0 || pr.CheckRuns[marked].ID != 10 || pr.CheckRuns[marked].Conclusion != record.RunFailed || len(pr.Failing)+len(pr.Cancelled) != 0 {
		t.Fatalf("the merger was woken without the newer conclusion on the same verification run: %+v", pr)
	}
}
