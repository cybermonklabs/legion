package record

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// Each statement that picks one role's row of an issue among many issues' rows answers from the
// row PhaseRowOf picks over the same rows (Phases): PhaseEntries, the implementer's commit of
// HandedOffWithoutOpenOrMergedPullRequest, and the reviewer's row of DeferredReviewRows and
// HasDeferredReviewRows. The rows of one role are written where the row now is not the first
// written and rows stand level on entry, so neither the table's order nor the entry alone decides.
// A stuck review's wait on an older row of the reviewer is no due review, and one on the row now is.
//
// The phases table keys a row by issue and role, which holds one row of each role, so this test
// gives its own database the key slice A2 of dispatch://INFRA-4377 brings, (issue, role,
// step_task, step_place), and writes its rows in plain SQL, since PutPhase writes on the key it
// has. Once A2 brings that key, this test drops the alter.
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
	// holds its commit beside an older row on the same entry that holds another.
	issues := []Issue{reviewing("LEGION-401", "LEGION"), reviewing("RVW-402", "RVW"), issueFixture("LEGION-403")}
	rows := []PhaseRow{
		{Issue: "LEGION-401", Role: claim.RoleReviewer, Claim: "r401-a-2", StepTask: "a", StepPlace: 2, Entry: 4, CompletedAt: at, Decision: stuck},
		{Issue: "LEGION-401", Role: claim.RoleReviewer, Claim: "r401-a-5", StepTask: "a", StepPlace: 5, Entry: 4, CompletedAt: at, Decision: stuck},
		{Issue: "LEGION-401", Role: claim.RoleReviewer, Claim: "r401-a-1", StepTask: "a", StepPlace: 1, Entry: 2, CompletedAt: at},
		{Issue: "RVW-402", Role: claim.RoleReviewer, Claim: "r402-a-2", StepTask: "a", StepPlace: 2, Entry: 6, CompletedAt: at, Decision: stuck},
		{Issue: "RVW-402", Role: claim.RoleReviewer, Claim: "r402-a-4", StepTask: "a", StepPlace: 4, Entry: 6, CompletedAt: at},
		{Issue: "RVW-402", Role: claim.RoleReviewer, Claim: "r402-a-1", StepTask: "a", StepPlace: 1, Entry: 3, CompletedAt: at, Decision: stuck},
		{Issue: "LEGION-403", Role: claim.RoleImplementer, Claim: "i403-a-1", StepTask: "a", StepPlace: 1, Entry: 5, HandoffCommit: "step-1-head"},
		{Issue: "LEGION-403", Role: claim.RoleImplementer, Claim: "i403-a-3", StepTask: "a", StepPlace: 3, Entry: 5, HandoffCommit: "step-3-head"},
		{Issue: "LEGION-403", Role: claim.RoleImplementer, Claim: "i403-a-2", StepTask: "a", StepPlace: 2, Entry: 2},
	}
	inTx(t, st, func(tx pgx.Tx) {
		var key string
		must(t, tx.QueryRow(ctx, `select conname from pg_constraint where conrelid = 'phases'::regclass and contype = 'p'`).Scan(&key))
		_, err := tx.Exec(ctx, `alter table phases drop constraint `+pgx.Identifier{key}.Sanitize()+`, add primary key (issue, role, step_task, step_place)`)
		must(t, err)
		for _, issue := range issues {
			must(t, records.PutIssue(ctx, tx, issue))
		}
		for _, row := range rows {
			var decision []byte
			if row.Decision != nil {
				decision, err = json.Marshal(row.Decision)
				must(t, err)
			}
			_, err := tx.Exec(ctx, `insert into phases (issue, role, claim, handoff_commit, rounds, verdict, entry, step_task, step_place, completed_at, decision)
				values ($1, $2, $3, $4, 0, '', $5, $6, $7, $8, $9::jsonb)`,
				row.Issue, string(row.Role), string(row.Claim), row.HandoffCommit, row.Entry, row.StepTask, row.StepPlace, row.CompletedAt, decision)
			must(t, err)
		}
	})

	inTx(t, st, func(tx pgx.Tx) {
		// The row now of each role, as PhaseRowOf picks it over the rows Phases reads back: the
		// fixture's own claim, so the rows stand as this test says.
		now := map[PhaseRole]PhaseRow{}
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
			row := PhaseRowOf(read, want.role)
			if row.Claim != want.claim {
				t.Fatalf("PhaseRowOf(%s's %s) = the row of %q, want %q", want.issue, want.role, row.Claim, want.claim)
			}
			now[PhaseRole{Issue: want.issue, Role: want.role}] = row
		}

		entries, err := records.PhaseEntries(ctx, tx, []string{"LEGION-401", "RVW-402", "LEGION-403"})
		must(t, err)
		if len(entries) != len(now) {
			t.Fatalf("PhaseEntries = %+v, want one entry for each of %d roles", entries, len(now))
		}
		for key, row := range now {
			if got := entries[key]; got.Claim != row.Claim || got.Entry != row.Entry || got.StepTask != row.StepTask {
				t.Errorf("PhaseEntries[%s's %s] = %+v, want the row now of %q on entry %d", key.Issue, key.Role, got, row.Claim, row.Entry)
			}
		}

		implementer := now[PhaseRole{Issue: "LEGION-403", Role: claim.RoleImplementer}]
		handedOff, err := records.HandedOffWithoutOpenOrMergedPullRequest(ctx, tx, "LEGION")
		must(t, err)
		listed := make([]string, len(handedOff))
		for i, issue := range handedOff {
			listed[i] = issue.Issue.Key + " at " + issue.Commit
		}
		if want := []string{"LEGION-403 at " + implementer.HandoffCommit}; !slices.Equal(listed, want) {
			t.Errorf("HandedOffWithoutOpenOrMergedPullRequest = %q, want %q: the commit of its implementer's row now", listed, want)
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
			{"LEGION", []claim.Token{now[PhaseRole{Issue: "LEGION-401", Role: claim.RoleReviewer}].Claim}},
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
