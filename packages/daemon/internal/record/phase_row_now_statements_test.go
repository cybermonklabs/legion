package record_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	. "github.com/sjawhar/legion/daemon/internal/record"
)

// The deferred-review statements pick the row RoleRowNow picks over the same rows (Phases) and
// runs (EntryRuns). The handed-off read instead picks the task's current implementer step, here
// step 1, whose row also happens to be that role's row now. A row now is the row of the step whose
// run raised the role's highest entry (rowNowOrder), and a phase worker's row holds no entry of
// its own (PutPhase), so the runs decide:
// the rows of one role are written where the row now is neither the first written nor the row of
// the role's last place, and each role's last run moved it back to an earlier place than one it
// ran before, so neither the table's order nor the step's place decides. A stuck review's wait on
// an older row of the reviewer is no due review, and one on the row now is.
//
// The record keys phases by the issue, the role and the step, so it holds several rows of one
// role, which PutPhase writes, and each run of a step stores the role that works it (Run.Role)
// from the plan rows in force at its start, so each issue's plan names the role at every place a
// run of it starts.
func TestEveryStatementOfARolesRowAnswersFromItsRowNow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	at := time.Date(2026, 11, 22, 7, 0, 0, 0, time.UTC)
	stuck := &ReviewDecision{DeferredStuck: &DeferredReviewStuck{Repo: "acme/widgets", Number: 86, Head: "head", HandoffRecord: "review", HandoffVersion: 1}}
	reviewing := func(key, project string) Issue {
		issue := issueFixture(key)
		issue.Project, issue.Phase, issue.Parent = project, phase.Reviewing, nil
		return issue
	}
	// Of LEGION-401 the reviewer's row now carries the wait, beside an older row that carries one
	// too; of RVW-402 only older rows of the reviewer carry one. LEGION-403's implementer's row now
	// holds its commit beside an older row that holds another.
	// LEGION-404's reviewer steps are owner-keyed. Its highest entry is at step 1, whose
	// deferred review the SQL must find through the run's kept role, not its stored architect.
	const owner404 claim.Token = "legion-legion-legion-404-architect"
	issues := []Issue{reviewing("LEGION-401", "LEGION"), reviewing("RVW-402", "RVW"), issueFixture("LEGION-403"), reviewing("LEGION-404", "LEGION")}
	// lines is the role of each step of task a, the one task of each issue's plan, in order.
	lines := map[string][]claim.Role{
		"LEGION-401": {claim.RoleReviewer, claim.RoleReviewer, claim.RoleTester, claim.RoleTester, claim.RoleReviewer},
		"RVW-402":    {claim.RoleReviewer, claim.RoleReviewer, claim.RoleTester, claim.RoleReviewer},
		"LEGION-403": {claim.RoleImplementer, claim.RoleImplementer, claim.RoleImplementer},
		"LEGION-404": {claim.RoleReviewer, claim.RoleReviewer},
	}
	rows := []PhaseRow{
		{Issue: "LEGION-401", Role: claim.RoleReviewer, Claim: "r401-a-5", StepTask: "a", StepPlace: 5, CompletedAt: at, Decision: stuck},
		{Issue: "LEGION-401", Role: claim.RoleReviewer, Claim: "r401-a-2", StepTask: "a", StepPlace: 2, CompletedAt: at, Decision: stuck},
		{Issue: "LEGION-401", Role: claim.RoleReviewer, Claim: "r401-a-1", StepTask: "a", StepPlace: 1, CompletedAt: at},
		{Issue: "RVW-402", Role: claim.RoleReviewer, Claim: "r402-a-4", StepTask: "a", StepPlace: 4, CompletedAt: at, Decision: stuck},
		{Issue: "RVW-402", Role: claim.RoleReviewer, Claim: "r402-a-2", StepTask: "a", StepPlace: 2, CompletedAt: at},
		{Issue: "RVW-402", Role: claim.RoleReviewer, Claim: "r402-a-1", StepTask: "a", StepPlace: 1, CompletedAt: at, Decision: stuck},
		{Issue: "LEGION-403", Role: claim.RoleImplementer, Claim: "i403-a-3", StepTask: "a", StepPlace: 3, HandoffCommit: "step-3-head"},
		{Issue: "LEGION-403", Role: claim.RoleImplementer, Claim: "i403-a-1", StepTask: "a", StepPlace: 1, HandoffCommit: "step-1-head"},
		{Issue: "LEGION-403", Role: claim.RoleImplementer, Claim: "i403-a-2", StepTask: "a", StepPlace: 2},
		{Issue: "LEGION-404", Role: claim.RoleReviewer, Claim: owner404, StepTask: "a", StepPlace: 2, CompletedAt: at},
		{Issue: "LEGION-404", Role: claim.RoleReviewer, Claim: owner404, StepTask: "a", StepPlace: 1, CompletedAt: at, Decision: stuck},
	}
	// raised is each run of each issue's role, in the order they start, with the entry each start
	// raised, one above the one before it: the last is the role's entry now, at a place before
	// one the role ran earlier.
	raised := []struct {
		issue string
		place int
		entry int64
	}{
		{"LEGION-401", 1, 2}, {"LEGION-401", 5, 3}, {"LEGION-401", 2, 4},
		{"RVW-402", 1, 3}, {"RVW-402", 4, 4}, {"RVW-402", 2, 6},
		{"LEGION-403", 2, 2}, {"LEGION-403", 3, 3}, {"LEGION-403", 1, 4},
		{"LEGION-404", 2, 2}, {"LEGION-404", 1, 4},
	}
	inTx(t, st, func(tx pgx.Tx) {
		seeded := map[string]Issue{}
		for _, issue := range issues {
			if issue.Key == "LEGION-404" {
				steps := make([]PlanStep, len(lines[issue.Key]))
				for i, role := range lines[issue.Key] {
					steps[i] = PlanStep{Issue: issue.Key, Generation: issue.Generation, Task: "a", Position: i + 1,
						Role: string(role), Type: BuiltinDeployment.Roles[string(role)].Type, AgentKey: "owner"}
				}
				putPlan(t, tx, PlanVersion{Issue: issue.Key, Generation: issue.Generation, Version: 1, ArtifactID: planAuthor,
					Source: PlanSourceOwner, GivenBy: planOwner, GivenAt: planGivenAt},
					[]PlanTask{{Issue: issue.Key, Generation: issue.Generation, Task: "a", PlanVersion: 1, BlockText: "Build a.", State: TaskWaiting}},
					NameAgents(nil, nil, nil, steps))
			} else {
				putLine(t, tx, issue, "a", lines[issue.Key]...)
			}
			seeded[issue.Key] = seedAt(t, tx, issue, issue.Phase)
		}
		for _, row := range rows {
			must(t, records.PutPhase(ctx, tx, row))
		}
		// Each start ends the open run of its issue, as the settle of the move to its step does,
		// and raises its entry on the run it opens (workflow's enter, RunStart.Entry), under the
		// claim of its step's row.
		for i, run := range raised {
			row := rows[slices.IndexFunc(rows, func(row PhaseRow) bool { return row.Issue == run.issue && row.StepPlace == run.place })]
			started := startEntryRun(t, tx, seeded[run.issue], stepOf("a", run.place), row.Claim, run.entry, at.Add(time.Duration(i-len(raised))*time.Minute), row.Role)
			if run.issue == "LEGION-404" && (started.Role != claim.RoleArchitect || started.Kept.Role != string(claim.RoleReviewer)) {
				t.Fatalf("owner's actual review run = %+v", started)
			}
		}
	})

	inTx(t, st, func(tx pgx.Tx) {
		runs, err := records.EntryRuns(ctx, tx, []string{"LEGION-401", "RVW-402", "LEGION-403", "LEGION-404"})
		must(t, err)
		// The row now of each role, as RoleRowNow picks it over the rows Phases reads back and the
		// issue's runs: the fixture's own claim, so the rows stand as this test says.
		now := map[string]PhaseRow{}
		for _, want := range []struct {
			issue string
			role  claim.Role
			claim claim.Token
		}{
			{"LEGION-401", claim.RoleReviewer, "r401-a-2"},
			{"RVW-402", claim.RoleReviewer, "r402-a-2"},
			{"LEGION-403", claim.RoleImplementer, "i403-a-1"},
			{"LEGION-404", claim.RoleReviewer, owner404},
		} {
			read, err := records.Phases(ctx, tx, want.issue)
			must(t, err)
			row := RoleRowNow(read, runs, want.issue, want.role)
			if row.Claim != want.claim {
				t.Fatalf("RoleRowNow(%s's %s) = the row of %q, want %q", want.issue, want.role, row.Claim, want.claim)
			}
			if want.issue == "LEGION-404" && row.StepPlace != 1 {
				t.Fatalf("owner review row now is step %d, want its highest entry at step 1", row.StepPlace)
			}
			now[want.issue] = row
		}

		handedOff, err := records.HandedOffWithoutOpenOrMergedPullRequest(ctx, tx, "LEGION")
		must(t, err)
		listed := make([]string, len(handedOff))
		for i, issue := range handedOff {
			listed[i] = issue.Issue.Key + " at " + issue.Commit
		}
		if want := []string{"LEGION-403 at step-1-head"}; !slices.Equal(listed, want) {
			t.Errorf("HandedOffWithoutOpenOrMergedPullRequest = %q, want %q: the task's current implementer step", listed, want)
		}

		completedBy := at.Add(time.Hour)
		// claims is the claim of each of rows, which names the row among the fixture's.
		claims := func(rows []PhaseRow) []claim.Token {
			named := make([]claim.Token, len(rows))
			for i, row := range rows {
				named[i] = row.Claim
			}
			return named
		}
		for _, tc := range []struct {
			project string
			want    []claim.Token
		}{
			{"LEGION", []claim.Token{now["LEGION-401"].Claim, now["LEGION-404"].Claim}},
			{"RVW", []claim.Token{}},
		} {
			due, err := records.DeferredReviewRows(ctx, tx, tc.project, completedBy)
			must(t, err)
			if got := claims(due); !slices.Equal(got, tc.want) {
				t.Errorf("DeferredReviewRows(%s) = the rows of %q, want %q: the reviewer's row now where it waits, and no other", tc.project, got, tc.want)
			}
			has, err := records.HasDeferredReviewRows(ctx, tx, tc.project, completedBy)
			must(t, err)
			if has != (len(tc.want) > 0) {
				t.Errorf("HasDeferredReviewRows(%s) = %t, want %t", tc.project, has, len(tc.want) > 0)
			}
		}
	})
}
