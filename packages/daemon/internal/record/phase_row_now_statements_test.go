package record

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// Each statement that picks one role's row of a task among many issues' rows answers from the row
// TaskRowOf picks over the same rows (Phases): the implementer's commit of
// HandedOffWithoutOpenOrMergedPullRequest, of an issue whose rows all stand in one task, and the
// reviewer's row of DeferredReviewRows and HasDeferredReviewRows, the reviewer's latest row in each
// task. The rows of one role are written where the latest is not the first written and rows stand
// level on entry, so neither the table's order nor the entry alone decides. A stuck review's wait
// on an older row of the reviewer in the task is no due review, and one on its latest row is. The
// batched read of many issues' rows (PhasesOfIssues) answers every row of each issue, in Phases'
// order, each with its role, claim, step and entry.
//
// The record keys phases by the issue, the role and the step, so it holds several rows of one
// role, which PutPhase writes. Of LEGION-401 task b's reviewer step, started after a's, waits too,
// so both tasks' rounds are due: the fault it catches is the due reviews read off the reviewer's
// latest row of any task (its control: dueReviewRows' `distinct on (issue)` ordered by
// phaseRowNowOrder), under which a's wait is never due while b's row stands above it.
func TestEveryStatementOfARolesRowAnswersFromItsLatestRowInTheTask(t *testing.T) {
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
	// Of LEGION-401 the reviewer's latest row in task a carries the wait, beside an older row that
	// carries one too, and its row of task b carries one; of RVW-402 only older rows of the reviewer
	// carry one. LEGION-403's implementer's latest row holds its commit beside an older row on the
	// same entry that holds another.
	issues := []Issue{reviewing("LEGION-401", "LEGION"), reviewing("RVW-402", "RVW"), issueFixture("LEGION-403")}
	rows := []PhaseRow{
		{Issue: "LEGION-401", Role: claim.RoleReviewer, Claim: "r401-a-2", StepTask: "a", StepPlace: 2, Entry: 4, CompletedAt: at, Decision: stuck},
		{Issue: "LEGION-401", Role: claim.RoleReviewer, Claim: "r401-a-5", StepTask: "a", StepPlace: 5, Entry: 4, CompletedAt: at, Decision: stuck},
		{Issue: "LEGION-401", Role: claim.RoleReviewer, Claim: "r401-b-2", StepTask: "b", StepPlace: 2, Entry: 7, CompletedAt: at, Decision: stuck},
		{Issue: "LEGION-401", Role: claim.RoleReviewer, Claim: "r401-a-1", StepTask: "a", StepPlace: 1, Entry: 2, CompletedAt: at},
		{Issue: "RVW-402", Role: claim.RoleReviewer, Claim: "r402-a-2", StepTask: "a", StepPlace: 2, Entry: 6, CompletedAt: at, Decision: stuck},
		{Issue: "RVW-402", Role: claim.RoleReviewer, Claim: "r402-a-4", StepTask: "a", StepPlace: 4, Entry: 6, CompletedAt: at},
		{Issue: "RVW-402", Role: claim.RoleReviewer, Claim: "r402-a-1", StepTask: "a", StepPlace: 1, Entry: 3, CompletedAt: at, Decision: stuck},
		{Issue: "LEGION-403", Role: claim.RoleImplementer, Claim: "i403-a-1", StepTask: "a", StepPlace: 1, Entry: 5, HandoffCommit: "step-1-head"},
		{Issue: "LEGION-403", Role: claim.RoleImplementer, Claim: "i403-a-3", StepTask: "a", StepPlace: 3, Entry: 5, HandoffCommit: "step-3-head"},
		{Issue: "LEGION-403", Role: claim.RoleImplementer, Claim: "i403-a-2", StepTask: "a", StepPlace: 2, Entry: 2},
	}
	inTx(t, st, func(tx pgx.Tx) {
		for _, issue := range issues {
			must(t, records.PutIssue(ctx, tx, issue))
		}
		for _, row := range rows {
			must(t, records.PutPhase(ctx, tx, row))
		}
	})

	inTx(t, st, func(tx pgx.Tx) {
		// The latest row of each role in task a, as TaskRowOf picks it over the rows Phases reads
		// back: the fixture's own claim, so the rows stand as this test says.
		type roleOf struct {
			issue string
			role  claim.Role
		}
		now := map[roleOf]PhaseRow{}
		task, _ := TaskOf("a")
		for _, want := range []struct {
			issue string
			role  claim.Role
			claim claim.Token
		}{
			{"LEGION-401", claim.RoleReviewer, "r401-a-5"},
			{"RVW-402", claim.RoleReviewer, "r402-a-4"},
			{"LEGION-403", claim.RoleImplementer, "i403-a-3"},
		} {
			read, err := records.Phases(ctx, tx, want.issue)
			must(t, err)
			row := TaskRowOf(read, want.role, task)
			if row.Claim != want.claim {
				t.Fatalf("TaskRowOf(%s's %s, a) = the row of %q, want %q", want.issue, want.role, row.Claim, want.claim)
			}
			now[roleOf{want.issue, want.role}] = row
		}

		phases, err := records.PhasesOfIssues(ctx, tx, []string{"LEGION-401", "RVW-402", "LEGION-403"})
		must(t, err)
		for _, key := range []string{"LEGION-401", "RVW-402", "LEGION-403"} {
			read, err := records.Phases(ctx, tx, key)
			must(t, err)
			got := phases[key]
			if len(got) != len(read) {
				t.Fatalf("PhasesOfIssues[%s] = %d rows, want the %d rows Phases reads", key, len(got), len(read))
			}
			for i := range read {
				if g, w := got[i], read[i]; g.Issue != w.Issue || g.Role != w.Role || g.Claim != w.Claim || g.StepTask != w.StepTask ||
					g.StepPlace != w.StepPlace || g.Entry != w.Entry {
					t.Errorf("PhasesOfIssues[%s][%d] = %+v, want Phases' row %+v", key, i, g, w)
				}
			}
		}

		implementer := now[roleOf{"LEGION-403", claim.RoleImplementer}]
		handedOff, err := records.HandedOffWithoutOpenOrMergedPullRequest(ctx, tx, "LEGION")
		must(t, err)
		listed := make([]string, len(handedOff))
		for i, issue := range handedOff {
			listed[i] = issue.Issue.Key + " at " + issue.Commit
		}
		if want := []string{"LEGION-403 at " + implementer.HandoffCommit}; !slices.Equal(listed, want) {
			t.Errorf("HandedOffWithoutOpenOrMergedPullRequest = %q, want %q: the commit of its implementer's latest row in its one task", listed, want)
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
			{"LEGION", []claim.Token{now[roleOf{"LEGION-401", claim.RoleReviewer}].Claim, "r401-b-2"}},
			{"RVW", []claim.Token{}},
		} {
			due, err := records.DeferredReviewRows(ctx, tx, tc.project, completedBy)
			must(t, err)
			if got := claims(due); !slices.Equal(got, tc.want) {
				t.Errorf("DeferredReviewRows(%s) = the rows of %q, want %q: the reviewer's latest row in the task where it waits, and no other", tc.project, got, tc.want)
			}
			has, err := records.HasDeferredReviewRows(ctx, tx, tc.project, completedBy)
			must(t, err)
			if has != (len(tc.want) > 0) {
				t.Errorf("HasDeferredReviewRows(%s) = %t, want %t", tc.project, has, len(tc.want) > 0)
			}
		}
	})
}
