package record_test

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	. "github.com/sjawhar/legion/daemon/internal/record"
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
		_, got, err := records.StandingRun(ctx, tx, RunScope{Issue: issue.Key, Generation: generation, Claim: token, Phase: p})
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
				t.Errorf("%s: StandingRun(%s, %d, %s) = %t, want %t", tc.name, tc.token, tc.generation, tc.at, got, tc.want)
			}
		}

		stale := seeded
		stale.Phase = phase.Reviewing
		must(t, records.PutStanding(ctx, tx, stale, PhaseCopy{Phase: phase.Reviewing}))
		if !stands(t, tx, tester, issue.Generation, phase.Testing) {
			t.Errorf("the tester's start of testing stands no longer once the copy of the issue's phase names reviewing; want it standing: the run stands at testing")
		}

		must(t, records.HoldTask(ctx, tx, taskOf(t, tx, issue.Key, issue.Generation, plan.DefaultTask).ID, ""))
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

func TestAStartStandsOnARunThatRaisedNoEntryAtTheEntryItsPlaceRaisedLast(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	const tester claim.Token = "legion-legion-legion-211-tester"
	issue := issueFixture("LEGION-211")
	standsAt := func(t *testing.T, tx pgx.Tx, entry int64) bool {
		t.Helper()
		_, got, err := records.StandingRun(ctx, tx, RunScope{Issue: issue.Key, Generation: issue.Generation, Claim: tester,
			Phase: phase.Testing, Role: claim.RoleTester, Entry: entry})
		must(t, err)
		return got
	}
	want := func(t *testing.T, tx pgx.Tx, on string, cases map[int64]bool) {
		t.Helper()
		for entry, stands := range cases {
			if got := standsAt(t, tx, entry); got != stands {
				t.Errorf("on %s, a start of entry %d stands %t, want %t", on, entry, got, stands)
			}
		}
	}
	inTx(t, st, func(tx pgx.Tx) {
		seedAt(t, tx, issue, phase.Testing)
		raised := seedEntry(t, tx, issue.Key, claim.RoleTester, RunEntry{Entry: 3}, time.Time{})
		want(t, tx, "the run that raised entry 3", map[int64]bool{0: true, 2: false, 3: true, 4: false})

		if _, ended, err := records.EndRun(ctx, tx, raised.Ref, ""); err != nil || !ended {
			t.Fatalf("end the run that raised entry 3: ended %t, %v", ended, err)
		}
		reopened, err := startTestRun(ctx, tx, raised.Ref.Task(), raised.Ref.Place().TaskPlace(), tester, string(claim.RoleTester),
			RunEntry{}, time.Now().UTC().Truncate(time.Microsecond))
		must(t, err)
		if reopened.Entry.Entry != 0 || reopened.Claim != tester {
			t.Fatalf("setup: the reopened run is %s's and raised entry %d, want %s's raising none", reopened.Claim, reopened.Entry.Entry, tester)
		}
		want(t, tx, "the run that raised no entry after it", map[int64]bool{0: true, 2: false, 3: true, 4: false})
	})
}

func TestARunOfAGenerationItsRoleRaisedNoEntryInCarriesOnTheRolesLatestEntry(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	const key = "LEGION-213"
	const worker claim.Token = "legion-legion-legion-213-implementer"
	exec := func(t *testing.T, tx pgx.Tx, sql string) {
		t.Helper()
		if _, err := tx.Exec(ctx, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	want := func(t *testing.T, tx pgx.Tx, on string, cases map[int64]bool) {
		t.Helper()
		for entry, stands := range cases {
			_, got, err := records.StandingRun(ctx, tx, RunScope{Issue: key, Generation: 2, Claim: worker,
				Phase: phase.Implementing, Role: claim.RoleImplementer, Entry: entry})
			must(t, err)
			if got != stands {
				t.Errorf("%s, a start of entry %d stands %t, want %t", on, entry, got, stands)
			}
		}
	}
	inTx(t, st, func(tx pgx.Tx) {
		exec(t, tx, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
			values ('LEGION-213', 'LEGION-213', 'LEGION', 'a re-admitted issue', 'implementing', 2, 'in_progress', 'A', 1)`)
		exec(t, tx, `insert into step_starts (issue, generation, task, kind, place, starts, claim, run, entry, branch, role) values
			('LEGION-213', 1, 'default', 'step', 1, 1, 'legion-legion-legion-213-implementer', 'ended', 4, 'legion/LEGION-213', 'implementer'),
			('LEGION-213', 2, 'default', 'step', 1, 1, 'legion-legion-legion-213-implementer', 'open', 0, 'legion/LEGION-213', 'implementer')`)
		want(t, tx, "with no entry raised in run 2", map[int64]bool{0: true, 3: false, 4: true, 5: false})

		exec(t, tx, `insert into step_starts (issue, generation, task, kind, place, starts, claim, run, entry, branch, role) values
			('LEGION-213', 2, 'other', 'step', 1, 1, 'legion-legion-legion-213-implementer', 'ended', 1, 'legion/LEGION-213', 'implementer')`)
		want(t, tx, "once run 2 raised an entry at another place", map[int64]bool{0: true, 1: false, 4: false})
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
