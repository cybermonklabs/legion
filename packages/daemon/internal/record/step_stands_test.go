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

// StandingRun read with no task, role or entry is what a start or a delivery queued for a phase on
// a run reads of its claim's work: the claim runs one open run of the issue at that generation whose
// place's phase is that phase, and whose task is neither held nor stopped. A start of the phase its
// claim's open run stands at stands; a start of a phase that run has left, or has not reached, stands
// no longer, and neither does one on an earlier run, one of a claim whose run there has ended, or one
// whose task is held or stopped. It reads the runs and the task rows and never the copy of the
// issue's phase, so a copy that names another phase moves no answer.
//
// The faults it catches are a check of the copy of the issue's phase (its control: standingRunSQL
// joined to issues on `issues.phase = $4`, under which the start of testing stands no longer once
// the copy names reviewing), and a check that leaves the task's hold out (its control: the run
// fence's eligibility without its `not exists` clause, under which the held and the stopped task's
// start stands).
func TestAStepStandsWhereItsClaimsOpenRunStandsAtItsPhase(t *testing.T) {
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
		// The seed opened the tester's run at testing, as the entry into testing opens it, and
		// ended the implementer's run before it.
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

// A start names the entry its role stands on at its run's place (workflow's entryRunOn,
// record.EntryRunAt): the latest entry a run of the role raised there. The run open there need not
// have raised it: admission's start of a member's step whose worker it does not launch (workflow's
// startNamedStep), and the boot's run of a step no start of this release counted (workflow's
// OpenUncountedRuns), open the place's run with no entry, and that run carries on the entry raised
// before it. So a start of that entry stands on it, as a start that names no entry does, and a start
// of an older or a later entry does not. The control is the run that raised the entry itself, on
// which a start of that entry alone stands.
//
// The fault it catches is the fence holding a start to the entry the open run's own start raised
// (its control: matchingRunsSQL comparing `r.entry` with the start's entry): the boot's resume of a
// queued tester whose stop was cleared then stands no longer, and admission finishes its row
// (internal/daemon's TestABootResumesNoStoppedStepAndNoHeldParent, its control arm).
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

		// The run ends, and the place's next run opens with no entry, as admission's start of a
		// step whose worker it does not launch opens it.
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

// A run that raised no entry in a generation whose role has raised none in it yet — the first run
// of the role's step after a re-admission, opened by a start of a step whose worker it does not
// launch (workflow's startNamedStep) — carries on the highest entry the role raised on the issue,
// the number the generation's first raise rises above (record.EntryRunAt, RoleEntryRun), which
// the boot's resume of the queued owner names (workflow's entryRunOn): a start of that entry
// stands on it, and a start of an older or a later entry does not. Once the role has raised an
// entry in the generation at another place, the open run carries on its own place's latest entry
// in that generation, none, so only a start that names no entry stands.
//
// The fault it catches is the fence reading a run that raised no entry at its own place and
// generation alone (its control: runEntrySQL without its last branch), under which the boot's
// resume of entry 4 stands no longer, and admission finishes its row.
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
		// Run 1 raised entry 4 at the implementer's place and ended; run 2 opened the same place
		// with no entry.
		exec(t, tx, `insert into step_starts (issue, generation, task, kind, place, starts, claim, run, entry, branch, role) values
			('LEGION-213', 1, 'default', 'step', 1, 1, 'legion-legion-legion-213-implementer', 'ended', 4, 'legion/LEGION-213', 'implementer'),
			('LEGION-213', 2, 'default', 'step', 1, 1, 'legion-legion-legion-213-implementer', 'open', 0, 'legion/LEGION-213', 'implementer')`)
		want(t, tx, "with no entry raised in run 2", map[int64]bool{0: true, 3: false, 4: true, 5: false})

		// The role raises entry 1 in run 2 at the place of another task.
		exec(t, tx, `insert into step_starts (issue, generation, task, kind, place, starts, claim, run, entry, branch, role) values
			('LEGION-213', 2, 'other', 'step', 1, 1, 'legion-legion-legion-213-implementer', 'ended', 1, 'legion/LEGION-213', 'implementer')`)
		want(t, tx, "once run 2 raised an entry at another place", map[int64]bool{0: true, 1: false, 4: false})
	})
}

// A completion is of the phase of its claim's run (Run.Phase, on the run RunOfClaim reads): the
// phase of the place of the run the claim runs, or last ran, at the generation, as the plan rows
// of that generation read it, and none for a claim that runs no run there. The tester's open run
// is of testing, the implementer's ended run of implementing whatever the issue stands at, and the
// reviewer, whose step no run has reached, runs no run and completes no phase.
func TestACompletionIsOfThePhaseOfItsClaimsRun(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	const tester, implementer, reviewer claim.Token = "legion-legion-legion-209-tester", "legion-legion-legion-209-implementer",
		"legion-legion-legion-209-reviewer"
	issue := issueFixture("LEGION-209")
	inTx(t, st, func(tx pgx.Tx) {
		// The seed opened the tester's run at testing and ended the implementer's before it.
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
