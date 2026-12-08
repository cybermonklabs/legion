package workflow

import (
	"context"
	"log/slog"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/reviewround"
)

// The send of an owed entry whose row stores no task gives a reviewer its phase's resume task
// naming the round of its own step's task (sendOwedEntry, roundPhaseOf): where claims go by task,
// at the phase the copy of that task stands in, read on the issue as the record holds it, as a
// reviewer's start queued without its round names it (ReviewerTask), with the row the caller read
// on that task's step, whose entry the start carries; never at the phase the issue stands in, the
// phase of whichever running task comes first in today's order. On roundKey's plan (roundIssue),
// a's reviewer's row stands on entry 2 with no stored task and head-a reviewed, and b's
// reviewer-2's row on entry 3, entered last. With both tasks at their reviewer's step the send to
// a's reviewer names head-a and no entry, and it still does with b back at its tester's step, where
// the issue stands in testing. A plan of one task names the round at the issue's phase, as before.
//
// The fault it catches is the round named at the phase the issue stands in (its control:
// roundPhaseOf's `if !record.ClaimsByTask(s.plan) {` read as `if true {`, under which the send to
// a's reviewer while b tests names none for both).
func TestAnOwedEntrySentToAReviewerNamesTheRoundOfItsOwnTask(t *testing.T) {
	t.Parallel()
	owed := record.PhaseRow{Issue: roundKey, Role: claim.RoleReviewer, StepTask: "a", StepPlace: 3, Entry: 2, ReviewedHead: "head-a"}
	rows := []record.PhaseRow{owed, {Issue: roundKey, Role: claim.RoleReviewer, StepTask: "b", StepPlace: 3, Entry: 3,
		EntryTask: "Review b.", ReviewedHead: "head-b"}}
	round := reviewround.Sentences("head-a", 0)
	send := func(t *testing.T, issue record.Issue, stored *record.StoredPlan) record.SuperviseRequest {
		t.Helper()
		records := taskRecordsAt(t, issue, stored, rows)
		var step record.RunningStep
		for _, candidate := range issue.Running {
			if candidate.Task == "a" && candidate.Role == claim.RoleReviewer {
				step = candidate
				break
			}
		}
		if step.Task == "" {
			t.Fatalf("%s runs no step of a's reviewer: %+v", issue.Key, issue.Running)
		}
		s, err := scopeOfStepOn(issue, records.plan, step)
		if err != nil {
			t.Fatal(err)
		}
		var queued []record.OutboxRow
		e := New(startRecords{taskRecords: records, queued: &queued}, Config{},
			slog.New(slog.DiscardHandler))
		inNoTx(t, func(ctx context.Context, tx pgx.Tx) error {
			run, err := e.entryRunOn(ctx, tx, issue, s.walk, claim.RoleReviewer)
			if err != nil {
				return err
			}
			return e.sendOwedEntry(ctx, tx, s, claim.RoleReviewer, run, nil, startMarks{})
		})
		return oneQueuedStart(t, queued)
	}
	for _, tc := range []struct {
		name     string
		aAt, bAt int
	}{
		{"both tasks at their reviewer's step", 3, 3},
		{"b back at its tester's step, which the issue stands at", 3, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			issue, stored := roundIssue(t, tc.aAt, tc.bAt)
			issue.Tree = roundKey
			start := send(t, issue, stored)
			if start.Entry != 2 || !start.RoundNamed || start.PlanTask != "a" || !strings.HasSuffix(start.Task, round) {
				t.Errorf("the send to a's reviewer while %s stands in %s queued %+v, want a's resume task at entry 2 ending with %q",
					roundKey, issue.Phase, start, round)
			}
		})
	}

	t.Run("a plan of one task", func(t *testing.T) {
		t.Parallel()
		stored := &record.StoredPlan{
			Tasks: []record.PlanTask{{Task: "a", State: record.TaskRunning, Place: stepPlace(3)}},
			Steps: map[string][]record.PlanStep{"a": roundSteps("a", 1)},
		}
		issue := record.Issue{Key: roundKey, Project: "legion", Phase: phase.Reviewing, Generation: 1, Tree: roundKey}
		issue.Running = record.RunningOf(record.PhaseCopy{Phase: issue.Phase, Hold: issue.Hold}, true, []pods.RunningRow{{Task: "a", Kind: record.PlaceStep, Position: 3, Role: "reviewer",
			Agent: "reviewer", At: 3}})
		start := send(t, issue, stored)
		if start.Entry != 2 || !start.RoundNamed || !strings.HasSuffix(start.Task, round) {
			t.Errorf("the send to the reviewer of %s's one task queued %+v, want its resume task at entry 2 ending with %q, as before",
				roundKey, start, round)
		}
	})
}
