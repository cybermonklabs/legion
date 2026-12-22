package workflow

import (
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/classify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A read of GitHub's answer for a pull request at its conflicting head weighs the reviewer of the
// pull request's own task (ConflictReviewer, which the daemon's conflictReadsHeadChecks reads): where
// claims go by task, the reviewer's row where the task whose branch the pull request is on stands,
// gated on the phase that task stands in; never the reviewer's row now, which is the row of
// whichever task's reviewer entered last, nor the phase the issue stands in, which is the phase of
// whichever running task comes first in today's order. On roundKey's plan (roundIssue), b's
// reviewer-2 handed off at the conflicting head at entry 1, and a's reviewer at another head at
// entry 2. With both tasks at their reviewer's step, b's pull request needs the whole answer and
// a's does not. With a back at its tester's step, the issue stands in testing, and b's pull
// request still needs it, while a's is of a round that stands in no review. A plan of one task
// reads its running step's own row too (taskReviewer, record.RoleRowAt): here a's step at place 3,
// whose reviewer reviewed another head, not the reviewer's row now, which is the row of a step a
// later version took off a's line and holds the conflicting head.
//
// The fault it catches is the head weighed against another task's or removed step's report.
// The control is taskReviewer selecting the reviewer row with the highest Entry in rows instead
// of phaseRowIn(rows, s.issue, s.walk, claim.RoleReviewer), leaving s.at() unchanged.
// b's pull request then needs no whole answer while a's reviewer entered last, and a's one task
// needs it when the removed step's row holds the higher entry.
func TestAConflictingHeadIsWeighedAgainstTheReviewerOfItsOwnTask(t *testing.T) {
	t.Parallel()
	reviewed := func(task string, place int, entry int64, head string) record.PhaseRow {
		return record.PhaseRow{Issue: roundKey, Role: claim.RoleReviewer, StepTask: task, StepPlace: place, Entry: entry,
			HandoffRecord: "review", HandoffVersion: 1, HandoffCommit: head}
	}
	pull := func(branch string) record.PullRequest {
		return record.PullRequest{Issue: roundKey, Repo: "acme/widgets", Number: 86, Branch: branch, State: record.PullRequestOpen,
			HeadSHA: "conflicting", ConflictingHead: "conflicting"}
	}
	weigh := func(t *testing.T, records record.Store, tx pgx.Tx, pr record.PullRequest) (bool, bool) {
		t.Helper()
		reviewer, reviewing, err := ConflictReviewer(t.Context(), records, tx, pr)
		if err != nil {
			t.Fatalf("ConflictReviewer: %v", err)
		}
		return reviewing, reviewing && classify.ReviewedConflictingHead(&reviewer, &pr)
	}
	rows := []record.PhaseRow{reviewed("b", 3, 1, "conflicting"), reviewed("a", 3, 2, "earlier")}
	for _, tc := range []struct {
		name      string
		aAt, bAt  int
		task      string
		reviewing bool
		needed    bool
	}{
		{"b's pull request while a's reviewer entered last", 3, 3, "b", true, true},
		{"a's pull request, whose reviewer reviewed another head", 3, 3, "a", true, false},
		{"b's pull request while a's tester stands first", 2, 3, "b", true, true},
		{"a's pull request while a stands at its tester's step", 2, 3, "a", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			issue, stored := roundIssue(t, tc.aAt, tc.bAt)
			reviewing, needed := weigh(t, taskRecordsAt(t, issue, stored, rows), nil, pull("legion/"+roundKey+"."+tc.task))
			if reviewing != tc.reviewing || needed != tc.needed {
				t.Errorf("%s standing in %s: the round of task %s's pull request reviews %t and needs the whole answer %t, want %t and %t",
					roundKey, issue.Phase, tc.task, reviewing, needed, tc.reviewing, tc.needed)
			}
		})
	}

	t.Run("a plan of one task", func(t *testing.T) {
		t.Parallel()
		issue := record.Issue{Key: roundKey, Project: "legion", Phase: phase.Reviewing, Generation: 1}
		stored := &record.StoredPlan{
			Tasks: []record.PlanTask{{Task: "a", State: record.TaskRunning, Place: stepPlace(3)}},
			Steps: map[string][]record.PlanStep{"a": roundSteps("a", 1)},
		}
		rows := []record.PhaseRow{reviewed("a", 3, 1, "earlier"), reviewed("a", 4, 2, "conflicting")}
		reviewing, needed := weigh(t, taskRecordsAt(t, issue, stored, rows), nil, pull("legion/"+roundKey))
		if !reviewing || needed {
			t.Errorf("the round of %s's pull request reviews %t and needs the whole answer %t, want true and false", roundKey, reviewing, needed)
		}
	})

	t.Run("a migrated review with a stale copy", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		records := record.NewStore()
		issue := record.Issue{Key: roundKey, Tree: roundKey, Project: "legion", Generation: 1,
			Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main", Status: "needs_review"}
		// The step-runs migration gives an active legacy review this default task at step 4.
		seedAt(t, pool, issue, phase.Reviewing)
		place := record.StepPlace{Task: defaultTask, Kind: record.PlaceStep, Place: 4}
		run := seedRunAt(t, pool, roundKey, issue.Generation, place, wakeTokenOf(t, roundKey, claim.RoleReviewer),
			record.RunEntry{Entry: 1}, stepClock, false)
		if at, ok := run.Phase(); !ok || at != phase.Reviewing || run.Mark != record.RunEnded {
			t.Fatalf("the stored review run stands at %s (known %t) with mark %s, want reviewing and ended", at, ok, run.Mark)
		}
		execSQL(t, pool, `update issues set phase = 'testing' where key = $1`, roundKey)
		seedRecord(t, pool, func(tx pgx.Tx) error {
			ctx := t.Context()
			pr := pull("legion/" + roundKey)
			at, hold, _, _, gotPlace, ok, err := StandingOfPullRequest(ctx, records, tx, pr)
			if err != nil {
				return err
			}
			if !ok || at != phase.Reviewing || hold != nil || gotPlace != stepPlace(4) {
				t.Errorf("standing with a testing copy = %s, hold %+v, place %+v, found %t, want reviewing at step 4 without a hold",
					at, hold, gotPlace, ok)
			}
			for _, tc := range []struct {
				head   string
				needed bool
			}{{"earlier", false}, {"conflicting", true}} {
				if err := records.PutPhase(ctx, tx, reviewed(defaultTask, 4, 0, tc.head)); err != nil {
					return err
				}
				reviewing, needed := weigh(t, records, tx, pr)
				if !reviewing || needed != tc.needed {
					t.Errorf("with the migrated review at %s, the pull request reviews %t and needs the whole answer %t, want true and %t",
						tc.head, reviewing, needed, tc.needed)
				}
			}
			return nil
		})
	})

	t.Run("a planless issue with a stale review copy", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		records := record.NewStore()
		issue := record.Issue{Key: roundKey, Tree: roundKey, Project: "legion", Generation: 1,
			Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main", Status: "todo"}
		seedRecord(t, pool, func(tx pgx.Tx) error {
			ctx := t.Context()
			if err := records.PutStanding(ctx, tx, issue, record.PhaseCopy{Phase: phase.Admitted}); err != nil {
				return err
			}
			if err := records.PutPhase(ctx, tx, reviewed("", 0, 0, "conflicting")); err != nil {
				return err
			}
			pr := pull("legion/" + roundKey)
			for _, copy := range []record.PhaseCopy{
				{Phase: phase.Reviewing},
				{Phase: phase.Held, Hold: &record.Hold{From: phase.Reviewing, Reason: record.HoldEscalated}},
			} {
				if err := records.PutStanding(ctx, tx, issue, copy); err != nil {
					return err
				}
				at, hold, _, _, _, ok, err := StandingOfPullRequest(ctx, records, tx, pr)
				if err != nil {
					return err
				}
				if !ok || at != phase.Admitted || hold != nil {
					t.Errorf("standing with a %s copy but no task = %s, hold %+v, found %t, want admitted without a hold",
						copy.Phase, at, hold, ok)
				}
				if reviewing, needed := weigh(t, records, tx, pr); reviewing || needed {
					t.Errorf("conflict reviewer with a %s copy but no task: reviewing %t, needs the whole answer %t, want both false",
						copy.Phase, reviewing, needed)
				}
			}
			return nil
		})
		if got := planRowsOf(t, pool, roundKey); got != [3]int{} {
			t.Errorf("plan row counts = %v, want no plan, task or step rows", got)
		}
	})
}
