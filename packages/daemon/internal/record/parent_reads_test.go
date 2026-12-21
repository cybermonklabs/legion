package record

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

func TestParentWaitsProjectEligibility(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st, records := migratedStore(t), NewStore()
	// The controller uses the JSON time, not the database's microsecond-precision timestamps.
	since := planGivenAt.Add(time.Nanosecond)
	repairedSince := since.Add(time.Hour)
	inTx(t, st, func(tx pgx.Tx) {
		for _, tc := range []struct {
			key, project, dispatchStatus string
			phase                        phase.Phase
			reopened                     bool
			since                        *time.Time
		}{
			{"LEGION-2", "LEGION", "in_progress", phase.Done, true, &repairedSince},
			{"LEGION-1", "LEGION", "testing", phase.Verifying, false, &since},
			{"LEGION-3", "LEGION", "in_progress", phase.Done, false, &since},
			{"LEGION-4", "LEGION", "backlog", phase.Done, true, &since},
			{"LEGION-5", "LEGION", "in_progress", phase.Implementing, false, &since},
			{"LEGION-6", "LEGION", "testing", phase.Verifying, false, nil},
			{"OTHER-1", "OTHER", "in_progress", phase.Done, true, &since},
		} {
			issue := issueFixture(tc.key)
			issue.Project, issue.DispatchStatus = tc.project, tc.dispatchStatus
			wait, err := json.Marshal(StoredWait{ChildWaitSince: tc.since, ReopenedParent: tc.reopened})
			must(t, err)
			issue.CloseWait = wait
			must(t, records.PutStanding(ctx, tx, issue, PhaseCopy{Phase: tc.phase}))
		}
		got, err := records.ParentWaits(ctx, tx, "LEGION")
		must(t, err)
		want := []ParentWait{{Issue: "LEGION-1", Since: since}, {Issue: "LEGION-2", Since: repairedSince}}
		if !slices.EqualFunc(got, want, func(a, b ParentWait) bool { return a.Issue == b.Issue && a.Since.Equal(b.Since) }) {
			t.Fatalf("ParentWaits = %+v, want %+v", got, want)
		}
	})
}
