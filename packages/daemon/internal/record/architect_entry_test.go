package record_test

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	. "github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

// A root's architect holds a row of the phases record carrying the entry its work stands at,
// that entry's task and the moment it was raised (PhaseRow.Entry, EntryTask, EntryRaisedAt), as a
// phase worker's run carries its own (Run.Entry, Run.StartedAt): the architect runs no step, so its
// entry stays on its row (ArchitectRow), and a worker's is the run its start raised
// (RoleEntryRun). Its claim carries the entry it was queued a task of and the entry its worker
// took (supervise.Claim.GivenEntry and ServedEntry) exactly as a phase worker's claim does, read
// back through the same statements. So what the architect was handed, what that work is and how
// long it has stood are facts of the record, and a reader asks the architect's standing the same
// question it asks a tester's: is the entry the role stands on above the entry the claim was
// given?
func TestARootArchitectEntryIsHeldOnItsPhasesRowAsAPhaseWorkersIsOnItsRun(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	issue := issueFixture("LEGION-288")
	raised := time.Date(2026, 11, 2, 9, 0, 0, 0, time.UTC)
	const architectToken, testerToken = claim.Token("legion-legion-288-architect"), claim.Token("legion-legion-288-tester")
	const architectTask = "A person answered your ask ask-1 on LEGION-288."
	const testerTask = "Continue LEGION-288. Phase: testing."

	inTx(t, st, func(tx pgx.Tx) {
		seedAt(t, tx, issue, issue.Phase)
		must(t, records.PutPhase(ctx, tx, PhaseRow{Issue: issue.Key, Role: claim.RoleArchitect, Claim: architectToken,
			Entry: 3, EntryTask: architectTask, EntryRaisedAt: raised}))
		must(t, records.PutPhase(ctx, tx, PhaseRow{Issue: issue.Key, Role: claim.RoleTester, Claim: testerToken}))
		seedEntry(t, tx, issue.Key, claim.RoleTester, RunEntry{Entry: 2, Task: testerTask}, raised)
	})
	// The architect was queued the work of entry 2 and its turn took it; the tester holds the
	// work of the entry its own run names. Both claims are read the same way.
	must(t, claimWritten(st.PutClaim(ctx, supervise.Claim{Token: architectToken, Project: issue.Project, Tree: issue.Tree,
		Issue: issue.Key, Role: claim.RoleArchitect, Generation: issue.Generation, State: supervise.StateReady,
		GivenEntry: 2, ServedEntry: 2})))
	must(t, claimWritten(st.PutClaim(ctx, supervise.Claim{Token: testerToken, Project: issue.Project, Tree: issue.Tree,
		Issue: issue.Key, Role: claim.RoleTester, Generation: issue.Generation, State: supervise.StateWorking,
		GivenEntry: 2, ServedEntry: 2})))

	rows := map[claim.Role]PhaseRow{}
	var tester Run
	inTx(t, st, func(tx pgx.Tx) {
		read, err := records.Phases(ctx, tx, issue.Key)
		must(t, err)
		for _, row := range read {
			rows[row.Role] = row
		}
		runs, err := records.EntryRuns(ctx, tx, []string{issue.Key})
		must(t, err)
		var ran bool
		if tester, ran = RoleEntryRun(runs, issue.Key, claim.RoleTester); !ran {
			t.Fatalf("%s holds no run of the tester whose start raised an entry, want the one the fixture started", issue.Key)
		}
	})
	architect, held := rows[claim.RoleArchitect]
	if !held {
		t.Fatalf("%s holds no phases row of the architect, want the one the fixture wrote", issue.Key)
	}
	if architect.Entry != 3 || architect.EntryTask != architectTask || !architect.EntryRaisedAt.Equal(raised) {
		t.Fatalf("the architect's row = entry %d, task %q, raised at %s; want entry 3 carrying %q, raised at %s",
			architect.Entry, architect.EntryTask, architect.EntryRaisedAt, architectTask, raised)
	}
	if tester.Entry.Entry != 2 || tester.Entry.Task != testerTask || !tester.StartedAt.Equal(raised) {
		t.Fatalf("the tester's run = entry %d, task %q, started at %s; want entry 2 carrying %q, started at %s",
			tester.Entry.Entry, tester.Entry.Task, tester.StartedAt, testerTask, raised)
	}
	// standsOn is the entry each role stands on: the architect's row's, the tester's run's.
	standsOn := map[claim.Role]int64{claim.RoleArchitect: architect.Entry, claim.RoleTester: tester.Entry.Entry}

	// The two roles are read through one statement, and the architect's run answers as the
	// tester's does: its claim, and the entry that claim was queued a task of.
	assertOwed := func(what string, wantArchitect, wantTester bool) {
		t.Helper()
		inTx(t, st, func(tx pgx.Tx) {
			runs, err := records.RoleRuns(ctx, tx, []RoleRunKey{
				RunKey(architectToken, issue, claim.RoleArchitect), RunKey(testerToken, issue, claim.RoleTester)})
			must(t, err)
			for _, role := range []struct {
				role  claim.Role
				token claim.Token
				want  bool
			}{
				{claim.RoleArchitect, architectToken, wantArchitect},
				{claim.RoleTester, testerToken, wantTester},
			} {
				run := runs[role.token]
				if run.Claim == nil {
					t.Fatalf("the run of the %s carries no claim %s, want the one the fixture wrote", role.role, what)
				}
				entry := standsOn[role.role]
				if owed := entry > run.Claim.GivenEntry; owed != role.want {
					t.Fatalf("%s the %s is owed = %t on entry %d against the entry %d its claim was given, want owed = %t",
						what, role.role, owed, entry, run.Claim.GivenEntry, role.want)
				}
			}
		})
	}
	assertOwed("as the fixture wrote them", true, false)

	// The entry the architect's claim is queued is what closes that difference, as it is for a
	// phase worker: queue it the work of the entry its row names and it holds its work.
	must(t, claimWritten(st.PutClaim(ctx, supervise.Claim{Token: architectToken, Project: issue.Project, Tree: issue.Tree,
		Issue: issue.Key, Role: claim.RoleArchitect, Generation: issue.Generation, State: supervise.StateWorking,
		GivenEntry: 3, ServedEntry: 2})))
	assertOwed("once the architect's claim was queued entry 3's task", false, false)

	// The entry its worker took is the claim's own record of the turn that confirmed that task,
	// and it is read back for the architect as for the tester.
	claims, err := testpg.ClaimSnapshot(ctx, st, issue.Project)
	must(t, err)
	served := map[claim.Token]supervise.Claim{}
	for _, held := range claims {
		served[held.Token] = held
	}
	if got := served[architectToken]; got.GivenEntry != 3 || got.ServedEntry != 2 {
		t.Fatalf("the architect's claim was given entry %d and served entry %d, want 3 and 2: it was queued entry 3's task and its turn took entry 2's",
			got.GivenEntry, got.ServedEntry)
	}
	if got := served[testerToken]; got.GivenEntry != 2 || got.ServedEntry != 2 {
		t.Fatalf("the tester's claim was given entry %d and served entry %d, want both 2", got.GivenEntry, got.ServedEntry)
	}
}

// A root architect's row keeps the wait a person answered where the resume of that answer raised
// its entry (PhaseRow.EntryAwaiting), which the sweep's send of the entry again renders at its
// send. The record holds it as it holds the task: written with the row and read back with it,
// each moment as the same instant, and taken away by a put that carries none. A re-admission
// clears it with the task (Store.ClearGeneration and ClearTreeGeneration, which the workflow
// engine calls with its forget for the kept decisions), and workflow's clear tests read it.
func TestTheArchitectEntryWaitRoundTrips(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	raised := time.Date(2026, 11, 2, 9, 0, 0, 0, time.UTC)
	const resumed = "A person answered your ask ask-1; read it. Continue."
	architectRow := func(key string) PhaseRow {
		t.Helper()
		var row PhaseRow
		inTx(t, st, func(tx pgx.Tx) {
			rows, err := records.Phases(ctx, tx, key)
			must(t, err)
			row = ArchitectRow(rows)
		})
		return row
	}
	answered := raised.Add(-time.Minute)
	wait := Awaiting{Ask: "ask-1", AnsweredAt: &answered, AnsweredBy: AnsweredByAsk, AnsweredDetail: "ask-1",
		Since: EventMark{Seq: 7, At: raised.Add(-time.Hour)}}
	issue := issueFixture("LEGION-291")
	row := PhaseRow{Issue: issue.Key, Role: claim.RoleArchitect, Claim: "architect", Entry: 3,
		EntryTask: resumed, EntryAwaiting: &wait, EntryRaisedAt: raised}
	inTx(t, st, func(tx pgx.Tx) {
		seedAt(t, tx, issue, issue.Phase)
		must(t, records.PutPhase(ctx, tx, row))
	})
	got := architectRow(issue.Key)
	if got.EntryTask != resumed || got.EntryAwaiting == nil || !sameInstant(got.EntryAwaiting.AnsweredAt, &answered) ||
		!got.EntryAwaiting.Since.At.Equal(wait.Since.At) {
		t.Fatalf("the architect's row = task %q, wait %+v; want %q holding %+v, as it was put", got.EntryTask, got.EntryAwaiting, resumed, wait)
	}
	held, put := *got.EntryAwaiting, wait
	held.AnsweredAt, held.Since.At, put.AnsweredAt, put.Since.At = nil, time.Time{}, nil, time.Time{}
	if held != put {
		t.Fatalf("the architect's row holds the wait %+v, want %+v, as it was put", *got.EntryAwaiting, wait)
	}
	row.EntryAwaiting = nil
	inTx(t, st, func(tx pgx.Tx) { must(t, records.PutPhase(ctx, tx, row)) })
	if got := architectRow(issue.Key); got.EntryAwaiting != nil {
		t.Fatalf("the architect's row still holds the wait %+v after a put that carries none, want none", got.EntryAwaiting)
	}
}
