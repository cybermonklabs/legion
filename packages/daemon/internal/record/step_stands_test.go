package record_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/plan"
	. "github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record/recordtest"
)

func TestAStepStandsWhereItsClaimsOpenRunStandsAtItsPhase(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	const tester, implementer claim.Token = "legion-legion-legion-208-tester", "legion-legion-legion-208-implementer"
	issue := issueFixture("LEGION-208")
	stands := func(t *testing.T, tx pgx.Tx, token claim.Token, generation uint64, p phase.Phase) bool {
		t.Helper()
		got, err := records.StepStands(ctx, tx, issue.Key, generation, token, p, "")
		must(t, err)
		return got
	}
	inTx(t, st, func(tx pgx.Tx) {
		seeded := seedAt(t, tx, issue, phase.Testing)
		for _, tc := range []struct {
			name       string
			token      claim.Token
			generation uint64
			at         phase.Phase
			want       bool
		}{
			{"the tester's start of the phase its open run stands at", tester, issue.Generation, phase.Testing, true},
			{"the tester's start of a phase its run has left", tester, issue.Generation, phase.Implementing, false},
			{"the tester's start of a phase its run has not reached", tester, issue.Generation, phase.Reviewing, false},
			{"the tester's start of its phase on an earlier run", tester, issue.Generation - 1, phase.Testing, false},
			{"the implementer's start of the phase its ended run stood at", implementer, issue.Generation, phase.Implementing, false},
		} {
			if got := stands(t, tx, tc.token, tc.generation, tc.at); got != tc.want {
				t.Errorf("%s: StepStands(%s, %d, %s) = %t, want %t", tc.name, tc.token, tc.generation, tc.at, got, tc.want)
			}
		}

		stale := seeded
		stale.Phase = phase.Reviewing
		must(t, records.PutStanding(ctx, tx, stale, PhaseCopy{Phase: phase.Reviewing}))
		if !stands(t, tx, tester, issue.Generation, phase.Testing) {
			t.Errorf("the tester's start of testing stands no longer once the copy of the issue's phase names reviewing; want it standing: the run stands at testing")
		}

		must(t, recordtest.SeedHeldTask(ctx, tx, taskOf(t, tx, issue.Key, issue.Generation, plan.DefaultTask).ID, ""))
		if stands(t, tx, tester, issue.Generation, phase.Testing) {
			t.Errorf("the tester's start of testing stands while its task is held; want it standing no longer")
		}
		must(t, records.ReleaseTask(ctx, tx, taskOf(t, tx, issue.Key, issue.Generation, plan.DefaultTask).ID))
		if !stands(t, tx, tester, issue.Generation, phase.Testing) {
			t.Errorf("the tester's start of testing stands no longer after its task's release; want it standing again")
		}
		must(t, records.StopTask(ctx, tx, taskOf(t, tx, issue.Key, issue.Generation, plan.DefaultTask).ID, "task default of "+issue.Key+" was stopped by its owner"))
		if stands(t, tx, tester, issue.Generation, phase.Testing) {
			t.Errorf("the tester's start of testing stands while its task is stopped; want it standing no longer")
		}
	})
}

func TestACompletionIsOfThePhaseOfItsClaimsRun(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	const tester, implementer, reviewer claim.Token = "legion-legion-legion-209-tester", "legion-legion-legion-209-implementer",
		"legion-legion-legion-209-reviewer"
	issue := issueFixture("LEGION-209")
	inTx(t, st, func(tx pgx.Tx) {
		seedAt(t, tx, issue, phase.Testing)
		for _, tc := range []struct {
			token claim.Token
			want  phase.Phase
			ran   bool
		}{
			{tester, phase.Testing, true},
			{implementer, phase.Implementing, true},
			{reviewer, "", false},
		} {
			run, found, err := records.RunOfClaim(ctx, tx, issue.Key, issue.Generation, tc.token)
			must(t, err)
			got, ran := run.Phase()
			if !found {
				got, ran = "", false
			}
			if got != tc.want || ran != tc.ran {
				t.Errorf("the phase of %s's run = %q, %t (run found: %t); want %q, %t", tc.token, got, ran, found, tc.want, tc.ran)
			}
		}
	})
}
