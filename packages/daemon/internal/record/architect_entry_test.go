package record_test

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	. "github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
)

func TestARootArchitectEntryIsHeldOnItsPhasesRowAsAPhaseWorkersIsOnItsRun(t *testing.T) {
	t.Parallel()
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
	standsOn := map[claim.Role]int64{claim.RoleArchitect: architect.Entry, claim.RoleTester: tester.Entry.Entry}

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

	must(t, claimWritten(st.PutClaim(ctx, supervise.Claim{Token: architectToken, Project: issue.Project, Tree: issue.Tree,
		Issue: issue.Key, Role: claim.RoleArchitect, Generation: issue.Generation, State: supervise.StateWorking,
		GivenEntry: 3, ServedEntry: 2})))
	assertOwed("once the architect's claim was queued entry 3's task", false, false)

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

func TestTheArchitectEntryWaitRoundTrips(t *testing.T) {
	t.Parallel()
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
