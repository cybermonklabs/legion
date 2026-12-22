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

// The send of an owed entry whose run stores no task gives a reviewer its phase's resume task
// naming the round of its own step's task (sendOwedEntry, namingReviewRun), at the phase that
// task's canonical scope stands in (TaskScope.at), as a reviewer's start queued without its round
// names it (RoundTask). Its reviewed head is read from the task's own report and its entry
// from the stored run, never at the issue's phase, which is the phase of whichever running task
// comes first in today's order. On roundKey's plan (roundIssue), a's reviewer's row stands on
// entry 2 with no stored task and head-a reviewed, and b's
// reviewer-2's row on entry 3, entered last. With both tasks at their reviewer's step the send to
// a's reviewer names head-a and no entry, and it still does with b back at its tester's step, where
// the issue stands in testing. A plan of one task names the round at the issue's phase, as before.
//
// The fault it catches is the round named at the issue's phase rather than the task's.
// The control is sendOwedEntry's reviewer branch reading at := s.issue.Phase instead of s.at():
// the send to a's reviewer while b tests names neither reviewed head nor round entry.
func TestAnOwedEntrySentToAReviewerNamesTheRoundOfItsOwnTask(t *testing.T) {
	t.Parallel()
	reviewer := func(task string, n int, entry int64, entryTask, head string) record.PhaseRow {
		worker := agentClaim(t, roundKey, roundSteps(task, n)[2].Agent)
		return record.PhaseRow{Issue: roundKey, Role: claim.RoleReviewer, Claim: worker, StepTask: task, StepPlace: 3, Entry: entry,
			EntryTask: entryTask, ReviewedHead: head, Reviews: map[claim.Token]record.ReviewRead{worker: {Head: head, Entry: entry}}}
	}
	rows := []record.PhaseRow{reviewer("a", 1, 2, "", "head-a"), reviewer("b", 2, 3, "Review b.", "head-b")}
	round := reviewround.RoundSentence("head-a")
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
			slog.New(slog.DiscardHandler), testCore)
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
