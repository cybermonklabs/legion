package record_test

import (
	"context"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
	. "github.com/sjawhar/legion/daemon/internal/record"
)

// IssuePhaseAndHold reads the issue's key, project, phase, status and hold, its hold as held_from
// alone with no reason, and no other field: the half of the record ActiveInWorkflow judges, which
// the workflow's half of the owner's merge-forward writes reads before each write of an issue. It
// answers the same ActiveInWorkflow as the whole record (Issue) for an issue in the workflow, a
// held one and a done one, and nil, with no error, for a key the record does not hold.
//
// The control: a read that leaves the hold out answers the held issue as active in the workflow.
func TestIssueStandingReadsTheIssuesStandingAlone(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := context.Background()
	records := NewStore()
	working := issueFixture("LEGION-208")
	held := issueFixture("LEGION-209")
	held.Phase, held.Hold = phase.Held, &Hold{From: phase.Testing, Reason: HoldTaskStopped}
	done := issueFixture("LEGION-210")
	done.Phase, done.Status = phase.Done, "done"
	// PutIssue writes no phase or hold: PutStanding is the one write of them, as the workflow's
	// writer makes it.
	inTx(t, st, func(tx pgx.Tx) {
		for _, issue := range []Issue{working, held, done} {
			must(t, records.PutIssue(ctx, tx, issue))
			must(t, records.PutStanding(ctx, tx, issue, PhaseCopy{Phase: issue.Phase, Hold: issue.Hold}))
		}
	})
	inTx(t, st, func(tx pgx.Tx) {
		for _, issue := range []Issue{working, held, done} {
			got, err := records.IssuePhaseAndHold(ctx, tx, issue.Key)
			must(t, err)
			want := Issue{Key: issue.Key, Project: issue.Project, Phase: issue.Phase, Status: issue.Status}
			if issue.Hold != nil {
				want.Hold = &Hold{From: issue.Hold.From}
			}
			if got == nil || !reflect.DeepEqual(*got, want) {
				t.Fatalf("IssuePhaseAndHold(%s) = %+v, want %+v", issue.Key, got, want)
			}
			whole, err := records.Issue(ctx, tx, issue.Key)
			must(t, err)
			if got.ActiveInWorkflow() != whole.ActiveInWorkflow() {
				t.Fatalf("IssuePhaseAndHold(%s).ActiveInWorkflow() = %t, want %t, the whole record's", issue.Key, got.ActiveInWorkflow(), whole.ActiveInWorkflow())
			}
		}
		if got, err := records.IssuePhaseAndHold(ctx, tx, "LEGION-404"); got != nil || err != nil {
			t.Fatalf("IssuePhaseAndHold of a key the record does not hold = %+v, %v; want nil, nil", got, err)
		}
	})
}
