package workflow

import (
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// C reviews A alone and implements nothing. Its reviewer completed with no verdict, while a
// person's request for changes made the report fail, so the core wrote fail evidence of A at the
// run's entry and join attempt; the report itself named no failed task. Then GitHub's approval
// replaced the old rejection on the row, and the base holds A's passed head: every input C attests
// is on main, and the report alone decides C's step. A maintainer's comment settles the round.
//
//   - The row keeps the report's list, empty (record.PhaseRow.FailedTasks): the evidence is
//     GitHub's, not the report's, so C passes on its report, with no defect.
//   - The control is a row the release before 20261222010428 wrote, which keeps no record of the
//     list: it reads as that release read it, the evidence the report's own names with no request
//     beside it to make it GitHub's, so the fail of A on main stands and records A's defect.
//
// The fault it catches is provenance read from GitHub's latest decision: an approval that replaced
// an old rejection turns GitHub-only fail evidence into a defect of the report.
func TestAnApprovalReplacingARejectionTurnsNoGitHubEvidenceIntoADefect(t *testing.T) {
	t.Parallel()
	for _, keeps := range []bool{true, false} {
		name := "the row keeps the report's empty list"
		if !keeps {
			name = "control: a row the release before wrote"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f, pr := attesterReported(t, attesterReport{failed: []string{"a"}, onMain: []string{"a"}, keeps: keeps,
				decision: &record.ReviewDecision{State: "approved", Head: headOne, Body: "ship it"}}, "a")
			before := tasksOf(t, f.pool, f.engine, f.issue.Key)["c"]
			mustTake(t, "a maintainer's comment", applyFactsRaw(t, f.pool, f.engine)("note", aNoteOn(pr)))
			c := tasksOf(t, f.pool, f.engine, f.issue.Key)["c"]
			if c.State == before.State && c.Place == before.Place && c.StepWait == before.StepWait {
				t.Fatalf("after the comment C = state %s, place %+v, wait %q; want it gone on", c.State, c.Place, c.StepWait)
			}
			defects := defectTexts(t, f)
			if keeps {
				if len(defects) != 0 {
					t.Fatalf("with the report's empty list kept, the defects are %q, want none: the evidence is GitHub's", defects)
				}
				return
			}
			if len(defects) != 1 {
				t.Fatalf("with a row the release before wrote, the defects are %q, want A's one, as that release read it", defects)
			}
		})
	}
}

// C reviews A alone and implements nothing; D needs C and merges. C's reviewer completed with its
// verdict pass, while a person's request for changes stood on the row, so the core wrote fail
// evidence of A at the run's entry and join attempt; the report named no failed task, and the
// rejection is still kept. The base holds A's passed head, and A never went back for that failure.
// The report alone decides C's step. A maintainer's comment settles the round.
//
//   - The row keeps the report's empty list: the evidence is GitHub's, the report a pass, so C
//     passes on it at once, joining no new attempt, with no defect.
//   - The control is a row the release before 20261222010428 wrote: the engine cannot tell the
//     evidence's writer, so it records no defect and hands the step to the core, which joins the
//     task again only where a failed input went back (returnedFailure, LEGION 2026-12-21). A never
//     went back, so nothing re-attests: its place and attempt stand.
//
// The fault it catches is an explicit pass beside a kept rejection retried by the engine as if its
// report might have failed A.
func TestAnExplicitPassBesideAKeptRejectionIsNotRetried(t *testing.T) {
	t.Parallel()
	for _, keeps := range []bool{true, false} {
		name := "the row keeps the report's empty list"
		if !keeps {
			name = "control: a row the release before wrote"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f, pr := attesterReported(t, attesterReport{verdict: "pass", failed: []string{"a"}, onMain: []string{"a"}, keeps: keeps, downstream: true,
				decision: &record.ReviewDecision{State: "changes_requested", Head: headOne, Body: "a is wrong", Person: true}}, "a")
			before := tasksOf(t, f.pool, f.engine, f.issue.Key)["c"]
			mustTake(t, "a maintainer's comment", applyFactsRaw(t, f.pool, f.engine)("note", aNoteOn(pr)))
			c := tasksOf(t, f.pool, f.engine, f.issue.Key)["c"]
			rejoined := c.StepWait == record.StepWaitJoin && c.JoinAttempt == before.JoinAttempt+1
			if !keeps {
				if rejoined || c.Place != before.Place || len(defectTexts(t, f)) != 0 {
					t.Fatalf("with a row the release before wrote, C after the comment = place %+v (was %+v), wait %q, attempt %d (was %d), defects %q; "+
						"want its place and attempt to stand with no defect: no input went back to re-attest",
						c.Place, before.Place, c.StepWait, c.JoinAttempt, before.JoinAttempt, defectTexts(t, f))
				}
				return
			}
			if rejoined || c.State == before.State && c.Place == before.Place && c.StepWait == before.StepWait || len(defectTexts(t, f)) != 0 {
				t.Fatalf("with the report's empty list kept, C after the comment = state %s, place %+v, wait %q, attempt %d (was %d), defects %q; "+
					"want it passed on its report, no new join, no defect", c.State, c.Place, c.StepWait, c.JoinAttempt, before.JoinAttempt, defectTexts(t, f))
			}
		})
	}
}

// defectTexts is the text of each defect of f's issue.
func defectTexts(t *testing.T, f *attestationFixture) []string {
	t.Helper()
	var texts []string
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		defects, err := record.NewStore().Defects(t.Context(), tx, f.issue.Key)
		for _, d := range defects {
			texts = append(texts, d.Text)
		}
		return err
	})
	return texts
}
