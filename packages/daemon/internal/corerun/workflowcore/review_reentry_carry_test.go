package workflowcore_test

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The settle enters a task's review again (the core's reenterReview) where its review holds no
// approval that decides the pull request's head, or where its work does not stand: the task stays at
// its review, not moved back, and the start the re-entry owes carries no report (an empty Handoff, as
// the Lean copy's ReenteredAt carries nothing). Its carrier starts the reviewer on the report of the
// step before the review where the record holds that step's completion, as the ordinary entry of the
// review did, and on no report where it holds none. The reviewer's own report of the round it runs
// again is never the report its new start carries.
//
// The fault it catches is a carrier that reads the re-entry's empty report as a worker's report the
// record must hold (reportOf with no re-entry case), under which the first three cases fail on "the
// record holds no completed row of that report", and the settle's transaction with them. The control
// is a start moved back with no report and no reason, which no move of the core owes: it is still
// refused.
func TestAReviewEnteredAgainStartsOnTheReportBeforeIt(t *testing.T) {
	t.Parallel()
	tested := record.PhaseRow{Role: claim.RoleTester, Claim: "legion-legion-legion-208-tester", StepPlace: 3, HandoffCommit: "c3",
		HandoffRecord: "tester-report", HandoffVersion: 1, HandoffSession: "ses-tester", HandoffReport: `{"head":"c3","verdict":"pass"}`,
		Verdict: workflow.VerdictPass, Summary: "tests pass"}
	// reenter has the core owe the reviewer's start of entry 2 at the review of task default, where
	// the reviewer's entry 1 ran, as the settle's re-entry owes it, over the record seed leaves.
	reenter := func(t *testing.T, seed func(r *rig), change func(*workflow.Owe)) (*rig, error) {
		t.Helper()
		r := newRig(t, phase.Reviewing, nil)
		r.seedEntry(claim.RoleReviewer, record.RunEntry{Entry: 1, Task: "review", Given: "review"})
		seed(r)
		task := r.load(workflow.Event{}).Tasks[0]
		if task.At < 1 || task.At > int64(len(task.Line)) || task.Line[task.At-1].Phase != workflow.Reviewing {
			t.Fatalf("setup: task default stands at place %d of %+v; want it at its review", task.At, task.Line)
		}
		review := task.Line[task.At-1]
		owe := workflow.Owe{Claim: review.Claim, Role: review.Role, Task: "default", Place: task.At, Phase: review.Phase, Entry: 2}
		if change != nil {
			change(&owe)
		}
		_, err := r.scripted(nil, workflow.Effect{Kind: workflow.EffectOweTask, Owe: owe}, opens(owe)).
			Apply(t.Context(), issueKey, "reenter-review", workflowcore.Event(issueKey, workflow.Event{}))
		return r, err
	}
	// reviewerStart is the one start of the reviewer the outbox holds.
	reviewerStart := func(t *testing.T, r *rig) record.SuperviseRequest {
		t.Helper()
		var found []record.SuperviseRequest
		for _, start := range r.starts() {
			if start.Role == claim.RoleReviewer {
				found = append(found, start)
			}
		}
		if len(found) != 1 {
			t.Fatalf("the outbox holds the starts %+v; want one start of the reviewer", r.starts())
		}
		return found[0]
	}

	t.Run("the tester's report before the review", func(t *testing.T) {
		t.Parallel()
		r, err := reenter(t, func(r *rig) { r.completed(tested) }, nil)
		if err != nil {
			t.Fatalf("the review entered again: %v", err)
		}
		if start := reviewerStart(t, r); !strings.Contains(start.Task, "Handoff commit: c3.") {
			t.Errorf("the reviewer's start tells %q; want it on the tester's report, Handoff commit: c3.", start.Task)
		}
	})

	t.Run("the completed step's row wins over a newer unscoped row", func(t *testing.T) {
		t.Parallel()
		r, err := reenter(t, func(r *rig) {
			r.completed(tested)
			other := tested
			other.Issue, other.StepPlace, other.CompletedAt = issueKey, 0, epoch
			other.HandoffCommit, other.HandoffRecord, other.HandoffReport = "other-head", "other-report", `{"head":"other-head"}`
			r.write(func(ctx context.Context, tx pgx.Tx) error {
				return record.NewStore().PutPhase(ctx, tx, other)
			})
		}, nil)
		if err != nil {
			t.Fatalf("the review entered again: %v", err)
		}
		if start := reviewerStart(t, r); !strings.Contains(start.Task, "Handoff commit: c3.") {
			t.Errorf("the reviewer got %q; want the preceding task step's own report at c3", start.Task)
		}
	})

	t.Run("no report before the review", func(t *testing.T) {
		t.Parallel()
		r, err := reenter(t, func(*rig) {}, nil)
		if err != nil {
			t.Fatalf("the review entered again: %v", err)
		}
		if start := reviewerStart(t, r); strings.Contains(start.Task, "Handoff commit:") {
			t.Errorf("the reviewer's start tells %q; want it on no report", start.Task)
		}
	})

	// The re-entry of a review whose approval is of another head than its pull request's (an
	// approval behind a push): the reviewer's own row holds its report and approval of h0, and its
	// new start carries the tester's report, not that one.
	t.Run("an approval of another head", func(t *testing.T) {
		t.Parallel()
		r, err := reenter(t, func(r *rig) {
			r.completed(tested)
			r.completed(record.PhaseRow{Role: claim.RoleReviewer, Claim: "legion-legion-legion-208-reviewer", StepPlace: 4, HandoffCommit: "h0",
				HandoffRecord: "reviewer-report", HandoffVersion: 1, HandoffSession: "ses-reviewer", HandoffReport: `{"head":"h0"}`, Summary: "approved",
				Decision: &record.ReviewDecision{State: workflow.DecisionApproved, Head: "h0"}})
		}, nil)
		if err != nil {
			t.Fatalf("the review entered again: %v", err)
		}
		start := reviewerStart(t, r)
		if !strings.Contains(start.Task, "Handoff commit: c3.") || strings.Contains(start.Task, "Handoff commit: h0.") {
			t.Errorf("the reviewer's start tells %q; want it on the tester's report (c3), not the reviewer's own (h0)", start.Task)
		}
	})

	t.Run("control: a start moved back with no report and no reason", func(t *testing.T) {
		t.Parallel()
		_, err := reenter(t, func(r *rig) { r.completed(tested) }, func(o *workflow.Owe) { o.MovedBack = true })
		if err == nil || !strings.Contains(err.Error(), "holds no completed row of that report") {
			t.Fatalf("the start moved back with no report and no reason answered %v; want it refused as a report the record does not hold", err)
		}
	})
}
