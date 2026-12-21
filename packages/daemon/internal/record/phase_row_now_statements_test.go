package record_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	. "github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

// The handed-off read uses the task's current implementer step after the task moved back.
func TestTheHandedOffStatementUsesTheCurrentImplementerStep(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	at := time.Date(2026, 11, 22, 7, 0, 0, 0, time.UTC)
	issue := issueFixture("LEGION-403")
	rows := []PhaseRow{
		{Issue: "LEGION-403", Role: claim.RoleImplementer, Claim: "i403-a-3", StepTask: "a", StepPlace: 3, HandoffCommit: "step-3-head"},
		{Issue: "LEGION-403", Role: claim.RoleImplementer, Claim: "i403-a-1", StepTask: "a", StepPlace: 1, HandoffCommit: "step-1-head"},
		{Issue: "LEGION-403", Role: claim.RoleImplementer, Claim: "i403-a-2", StepTask: "a", StepPlace: 2},
	}
	// raised is each run of each issue's role, in the order they start, with the entry each start
	// raised, one above the one before it: the last is the role's entry now, at a place before
	// one the role ran earlier.
	raised := []int{2, 3, 1}
	inTx(t, st, func(tx pgx.Tx) {
		putLine(t, tx, issue, "a", claim.RoleImplementer, claim.RoleImplementer, claim.RoleImplementer)
		seeded := seedAt(t, tx, issue, issue.Phase)
		for _, row := range rows {
			must(t, records.PutPhase(ctx, tx, row))
		}
		// Each start ends the open run of its issue, as the settle of the move to its step does,
		// and raises its entry on the run it opens (workflow's enter, RunStart.Entry), under the
		// claim of its step's row.
		for i, place := range raised {
			token := rows[slices.IndexFunc(rows, func(row PhaseRow) bool { return row.StepPlace == place })].Claim
			startEntryRun(t, tx, seeded, stepOf("a", place), token, int64(i+2), at.Add(time.Duration(i-len(raised))*time.Minute))
		}
	})

	inTx(t, st, func(tx pgx.Tx) {
		runs, err := records.EntryRuns(ctx, tx, []string{issue.Key})
		must(t, err)
		read, err := records.Phases(ctx, tx, issue.Key)
		must(t, err)
		if row := recordtest.RowNow(read, runs, issue.Key, claim.RoleImplementer); row.Claim != "i403-a-1" {
			t.Fatalf("the implementer's current row is %q, want i403-a-1", row.Claim)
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
	})
}
