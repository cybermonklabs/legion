package workflow

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func clockReads(engine *Engine, at time.Time) {
	engine.cfg.Clock = func() time.Time { return at }
}

// readmitsTheTree is the re-admission of LEGION-208's root LEGION-207 at at: the engine's clock
// reads at from here on, and the tree's generation is cleared (Engine.ClearTreeGeneration), as
// admission's re-admission clears it.
func readmitsTheTree(t *testing.T, pool *pgxpool.Pool, engine *Engine, at time.Time) {
	t.Helper()
	clockReads(engine, at)
	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		return engine.ClearTreeGeneration(ctx, tx, "LEGION-207", 1, at)
	})
}

// promotesTheReviewer is the promotion's start of LEGION-208's reviewer, mid-phase, at at
// (StartPromotedWorker), which raises the reviewer's entry at that moment.
func promotesTheReviewer(t *testing.T, pool *pgxpool.Pool, engine *Engine, at time.Time) {
	t.Helper()
	clockReads(engine, at)
	member := issueRecord(t, pool, "LEGION-208")
	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		return engine.startPromotedOn(ctx, tx, *member, claim.RoleReviewer)
	})
}

// An unknown merge state keeps an approving completion in its review step until a fresh read.
func mergeStateUnknown(t *testing.T, apply func(string, intake.Fact) intake.Result) {
	t.Helper()
	apply("merge-state-unknown", intake.PullRequestMergeability{Repo: "sjawhar/legion", Number: 42, Base: "main", HeadSHA: headOne,
		Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateUnknown})
}

func TestACompletionFromBeforeAReadmissionAppliedBeforeThePromotionMovesNoCommit(t *testing.T) {
	t.Parallel()
	pool, engine, apply := reviewedChild(t)
	const key = "LEGION-208"
	entered := engine.now()
	late := reviewCompletion(t, pool, key, headOne, "pass")

	readmitsTheTree(t, pool, engine, entered.Add(2*time.Hour))
	if result := apply("late-approval", late); result.Refusal == nil {
		t.Fatalf("the completion of the cleared review run was not refused: %+v", result)
	}
	assertPhase(t, pool, phase.Reviewing)
	if row := reviewerRow(t, pool); row.Decision != nil || row.ReviewedHead != "" || row.Completed() {
		t.Fatalf("the completion of the cleared run wrote review state: %+v", row)
	}

	promotesTheReviewer(t, pool, engine, entered.Add(3*time.Hour))
	promoted := reviewerEntry(t, pool)
	if task := promoted.Entry.Task; !endsNamingNoCommit(task, promoted.Entry.Entry) {
		t.Fatalf("the promoted reviewer's first task = %q, want no reviewed commit and entry %d",
			task, promoted.Entry.Entry)
	}
}

func TestAReviewCompletionAfterReadmissionMustNameThePromotedEntry(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	for _, current := range []bool{false, true} {
		name := "the cleared entry"
		if current {
			name = "the promoted entry"
		}
		t.Run(name, func(t *testing.T) {
			pool, engine, apply := reviewedChild(t)
			entered := engine.now()
			old := reviewerEntry(t, pool)
			report := reviewCompletionOfRun(key, old, headOne, "fail")
			readmitsTheTree(t, pool, engine, entered.Add(2*time.Hour))
			promotesTheReviewer(t, pool, engine, entered.Add(3*time.Hour))
			promoted := reviewerEntry(t, pool)
			if promoted.Entry.Entry != old.Entry.Entry+1 || !promoted.StartedAt.Equal(entered.Add(3*time.Hour)) {
				t.Fatalf("promoted entry = %d at %s, want %d at %s",
					promoted.Entry.Entry, promoted.StartedAt, old.Entry.Entry+1, entered.Add(3*time.Hour))
			}

			want := ""
			if current {
				report = reviewCompletionOfRun(key, promoted, headOne, "fail")
				mustTake(t, "completion of the promoted run", apply("complete", report))
				want = headOne
			} else {
				if result := apply("complete", report); refusalCode(result) != "HANDOFF_STALE_ENTRY" {
					t.Fatalf("completion of the cleared entry = %+v, want HANDOFF_STALE_ENTRY", result)
				}
				assertPhase(t, pool, phase.Reviewing)
				if row := reviewerRow(t, pool); row.Decision != nil || row.Completed() {
					t.Fatalf("the cleared entry wrote a decision or a completion: %+v", row)
				}
				move(t, pool, engine, key, TriggerBackward, stepPlace(2), record.PhaseRow{})
			}
			assertPhase(t, pool, phase.Implementing)
			if got := reviewerRow(t, pool).ReviewedHead; got != want {
				t.Fatalf("the reviewer retained head %q, want %q", got, want)
			}
			backToReviewing(t, pool, engine, 3)
			next := reviewerEntry(t, pool)
			readsReviewingTask(t, "the next round", next.Entry.Task, 3)
			if want == "" {
				if !endsNamingNoCommit(next.Entry.Task, next.Entry.Entry) {
					t.Fatalf("the next round's task = %q, want no reviewed commit", next.Entry.Task)
				}
			} else if !strings.Contains(next.Entry.Task, reviewedPartOf(want)) {
				t.Fatalf("the next round's task = %q, want it to name %s", next.Entry.Task, want)
			}
		})
	}
}

// Neither GitHub's clock nor a footer naming a superseded run can restore cleared review history.
func TestAGitHubReviewAfterReadmissionMovesNoCommit(t *testing.T) {
	t.Parallel()
	pool, engine, apply := reviewedChild(t)
	const key = "LEGION-208"
	mergeStateUnknown(t, apply)
	entered := engine.now()
	old, oldEntry := reviewerRow(t, pool), reviewerEntry(t, pool)
	if old.ReviewedHead != headOne || oldEntry.Entry.Task == "" {
		t.Fatalf("review history before readmission = %q and task %q, want %s and a task",
			old.ReviewedHead, oldEntry.Entry.Task, headOne)
	}
	readmitsTheTree(t, pool, engine, entered.Add(2*time.Hour))
	if cleared, clearedEntry := reviewerRow(t, pool), reviewerEntry(t, pool); cleared.ReviewedHead != "" || clearedEntry.Entry.Task != "" {
		t.Fatalf("readmission kept reviewed commit %q or task %q", cleared.ReviewedHead, clearedEntry.Entry.Task)
	}
	promotesTheReviewer(t, pool, engine, entered.Add(3*time.Hour))
	promoted := reviewerEntry(t, pool)
	if promoted.Entry.Entry != oldEntry.Entry.Entry+1 || !endsNamingNoCommit(promoted.Entry.Task, promoted.Entry.Entry) {
		t.Fatalf("the promotion gave entry %d task %q, want entry %d and no reviewed commit",
			promoted.Entry.Entry, promoted.Entry.Task, oldEntry.Entry.Entry+1)
	}
	for _, tc := range []struct {
		id, entry int64
		at        time.Time
		state     string
	}{
		{2, oldEntry.Entry.Entry, entered.Add(4 * time.Hour), "approved"},
		{3, promoted.Entry.Entry, time.Time{}, "changes_requested"},
		{4, 0, time.Time{}, "changes_requested"},
	} {
		review := intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: tc.id, State: tc.state,
			CommitID: headOne, Author: testReviewApp, Submitted: submittedAt(promoted.Claim, headOne, tc.entry), SubmittedAt: tc.at}
		mustTake(t, "GitHub review after readmission", apply(fmt.Sprintf("github-review-%d", tc.id), review))
		assertPhase(t, pool, phase.Reviewing)
		if row := reviewerRow(t, pool); row.Decision != nil || row.ReviewedHead != "" || row.Completed() {
			t.Fatalf("GitHub review %d restored cleared review state: %+v", tc.id, row)
		}
	}
	move(t, pool, engine, key, TriggerBackward, stepPlace(2), record.PhaseRow{})
	backToReviewing(t, pool, engine, 3)
	if next := reviewerEntry(t, pool); !endsNamingNoCommit(next.Entry.Task, next.Entry.Entry) {
		t.Fatalf("the next round's task = %q, want no reviewed commit", next.Entry.Task)
	}
}

// Consecutive promotions can give the same text to the same worker; only the run identifies
// which entry can record a verdict.
func TestACarriedReviewersCompletionMustNameThePromotionsEntry(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	for _, which := range []string{"before the promotion", "the promoted entry", "the first of two promotions"} {
		t.Run(which, func(t *testing.T) {
			pool, engine, apply := reviewRoundOne(t)
			entered := engine.now()
			mustTake(t, "the first round's completion", apply("request-changes-1", reviewCompletion(t, pool, key, headOne, "fail")))
			mergesForward(t, pool, engine, headOne, headTwo, reviewTestedAt.Add(time.Hour))
			backToReviewing(t, pool, engine, 2)
			before := reviewerEntry(t, pool)
			if row := reviewerRow(t, pool); row.ReviewedHead != headOne {
				t.Fatalf("round two's reviewer retained %q, want %s", row.ReviewedHead, headOne)
			}
			deliveredToCore(t, pool, engine, key)
			carried := issueRecord(t, pool, key)
			carried.Generation++
			seedAt(t, pool, *carried, phase.Reviewing)
			promotesTheReviewer(t, pool, engine, entered.Add(3*time.Hour))
			first := reviewerEntry(t, pool)
			run := first
			switch which {
			case "before the promotion":
				run = before
			case "the first of two promotions":
				deliveredToCore(t, pool, engine, key)
				promotesTheReviewer(t, pool, engine, entered.Add(4*time.Hour))
				second := reviewerEntry(t, pool)
				if first.Entry.Task != second.Entry.Task || second.Entry.Entry != first.Entry.Entry+1 {
					t.Fatalf("the two promotions gave tasks %q and %q at entries %d and %d, want identical text at consecutive entries",
						first.Entry.Task, second.Entry.Task, first.Entry.Entry, second.Entry.Entry)
				}
			}

			result := apply("request-changes-2", reviewCompletionOfRun(key, run, headTwo, "fail"))
			want := headOne
			switch which {
			case "the promoted entry":
				mustTake(t, "completion of the promoted entry", result)
				assertPhase(t, pool, phase.Implementing)
				want = headTwo
			case "before the promotion":
				if refusalCode(result) != "HANDOFF_STALE_GENERATION" {
					t.Fatalf("the superseded generation's completion = %+v, want HANDOFF_STALE_GENERATION", result)
				}
			case "the first of two promotions":
				if refusalCode(result) != "HANDOFF_STALE_ENTRY" {
					t.Fatalf("the superseded entry's completion = %+v, want HANDOFF_STALE_ENTRY", result)
				}
			}
			if which != "the promoted entry" {
				assertPhase(t, pool, phase.Reviewing)
				if row := reviewerRow(t, pool); row.Decision != nil || row.Completed() {
					t.Fatalf("completion of a superseded run wrote a decision or completion: %+v", row)
				}
			}
			if got := reviewerRow(t, pool).ReviewedHead; got != want {
				t.Fatalf("entry %d's completion left the reviewed commit %q, want %q", run.Entry.Entry, got, want)
			}
		})
	}
}

func TestOnlyACompletionOfTheEntryThatStandsMovesTheCommit(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	for _, tc := range []struct {
		name, verdict, decision string
		refusal                 string
		taskless                bool
	}{
		{name: "approve the current entry", verdict: "pass", decision: "approved"},
		{name: "request changes on the current entry", verdict: "fail", decision: "changes_requested"},
		{name: "missing entry", verdict: "fail", refusal: "HANDOFF_STALE_ENTRY"},
		{name: "an older entry of the same generation", verdict: "fail", refusal: "HANDOFF_STALE_ENTRY"},
		{name: "a run with no task delivered", verdict: "fail", taskless: true, refusal: "VERDICT_CALLER_FORBIDDEN"},
		{name: "another claim", verdict: "fail", refusal: "HANDOFF_NOT_THE_STEPS_WORKER"},
		{name: "missing commit", verdict: "fail", refusal: "VERDICT_COMMIT_REQUIRED"},
		{name: "missing verdict", refusal: "REVIEWER_VERDICT_REQUIRED"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool, engine, apply := reviewRoundOne(t)
			first := reviewerEntry(t, pool)
			mustTake(t, "the first round's completion", apply("request-changes-1", reviewCompletionOfRun(key, first, headOne, "fail")))
			mergesForward(t, pool, engine, headOne, headTwo, reviewTestedAt.Add(time.Hour))
			backToReviewing(t, pool, engine, 2)
			standing := reviewerEntry(t, pool)
			if row := reviewerRow(t, pool); row.ReviewedHead != headOne || standing.Entry.Entry <= first.Entry.Entry {
				t.Fatalf("second review round = %+v at entry %d, want %s at an entry above %d",
					row, standing.Entry.Entry, headOne, first.Entry.Entry)
			}
			if tc.taskless {
				if _, err := pool.Exec(t.Context(), "update step_starts set entry_task = '' where issue = $1 and role = 'reviewer' and entry = $2",
					key, standing.Entry.Entry); err != nil {
					t.Fatalf("take the task off the reviewer's run: %v", err)
				}
			}
			report := reviewCompletionOfRun(key, standing, headTwo, tc.verdict)
			switch tc.name {
			case "missing entry":
				report.Entry = 0
			case "an older entry of the same generation":
				report = reviewCompletionOfRun(key, first, headTwo, tc.verdict)
			case "another claim":
				report.Claim = wakeTokenOf(t, key, claim.RoleTester)
			case "missing commit":
				report.Commit = ""
			}
			result := apply("review-2", report)
			row := reviewerRow(t, pool)
			if tc.refusal != "" {
				if refusalCode(result) != tc.refusal {
					t.Fatalf("completion = %+v, want %s", result, tc.refusal)
				}
				assertPhase(t, pool, phase.Reviewing)
				if row.Decision != nil || row.Completed() || row.ReviewedHead != headOne {
					t.Fatalf("the refused completion changed the reviewer's row: %+v", row)
				}
				return
			}
			mustTake(t, "completion of the current review run", result)
			if row.Decision == nil || row.Decision.State != tc.decision || row.Decision.Head != headTwo ||
				!row.Completed() || row.ReviewedHead != headTwo {
				t.Fatalf("reviewer row = %+v, want a completion with %s at %s", row, tc.decision, headTwo)
			}
		})
	}
}
