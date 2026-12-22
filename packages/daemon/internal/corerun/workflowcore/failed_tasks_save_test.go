package workflowcore_test

import (
	"context"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A row's failed tasks are kept under the stamp of the report that named them
// (record.PhaseRow.ReportStamp, NamedFailedTasks). The reviewer's row holds {a} under the stamp of
// its h1 report; then a daemon of the release before 20261222010428 writes an h2 report on the row
// and leaves the list and its stamp behind, so a reader of this release takes the row as one of no
// record. A later save of that same h2 report — this one carrying the summary a later fact wrote,
// as the save of a row whose failure mark clears carries its own change — must leave the pair as it
// stands: it names no report the row holds, and the stale list stays
// unread. Its control is a save of a report newly accepted on the row, h3, which writes its own
// list and stamps it, so the row keeps what that report named.
//
// The fault it catches is a save that stamps any list it finds on the row, which binds a stale list
// to a report that never named it.
func TestASaveOfTheSameReportLeavesAStaleFailedTasksStampAsItStands(t *testing.T) {
	t.Parallel()
	for _, newReport := range []bool{false, true} {
		name := "a later save of the same report"
		if newReport {
			name = "control: a save of a report newly accepted"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, phase.Reviewing, nil)
			const reviewer = "legion-legion-legion-208-reviewer"
			r.write(func(ctx context.Context, tx pgx.Tx) error {
				row := record.PhaseRow{Issue: issueKey, Role: claim.RoleReviewer, StepTask: "default", StepPlace: 4,
					Claim: reviewer, HandoffCommit: "h1", HandoffRecord: "rec-review", HandoffVersion: 1, HandoffSession: "s-rev",
					Verdict: workflow.VerdictFail, CompletedAt: epoch, FailedTasks: []string{"a"}}
				row.FailedTasksReport = row.ReportStamp()
				if err := record.NewStore().PutPhase(ctx, tx, row); err != nil {
					return err
				}
				// The release before names no handoff commit of this release's columns: it writes its
				// own report on the row and leaves the list and its stamp as they stand.
				_, err := tx.Exec(ctx, `update phases set handoff_commit = 'h2' where issue = $1 and role = 'reviewer'`, issueKey)
				return err
			})
			head, list := "h2", []string(nil)
			if newReport {
				head, list = "h3", []string{"b"}
			}
			r.carry("save", func(s *workflow.State) {
				s.Rows = append(s.Rows, workflow.Row{Task: "default", Place: 4, Role: "reviewer", Claim: reviewer,
					Commit: head, Record: "rec-review", Version: 1, Session: "s-rev", Verdict: workflow.VerdictFail,
					Summary: "the save's own change", Completed: ms(epoch), FailedTasks: list})
			})
			var row record.PhaseRow
			r.write(func(ctx context.Context, tx pgx.Tx) error {
				rows, err := record.NewStore().Phases(ctx, tx, issueKey)
				if err != nil {
					return err
				}
				row, _ = record.StepRowOf(rows, claim.RoleReviewer, "default", 4)
				return nil
			})
			named, keeps := row.NamedFailedTasks()
			if newReport {
				if !keeps || !reflect.DeepEqual(named, []string{"b"}) {
					t.Fatalf("after the save of the h3 report the row names the failed tasks %#v, kept %t; want [b] kept: the report named them",
						named, keeps)
				}
				return
			}
			if keeps || named != nil {
				t.Fatalf("after a later save of the h2 report the row names the failed tasks %#v, kept %t; want none kept: its stamp %q names no report it holds (%q)",
					named, keeps, row.FailedTasksReport, row.ReportStamp())
			}
		})
	}
}
