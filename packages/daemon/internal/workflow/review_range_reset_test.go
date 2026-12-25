package workflow

import (
	"context"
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

func readmitsTheTree(t *testing.T, pool *pgxpool.Pool, engine *Engine, at time.Time) {
	t.Helper()
	clockReads(engine, at)
	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		return engine.ClearTreeGeneration(ctx, tx, "LEGION-207", 1, at)
	})
}

func promotesTheReviewer(t *testing.T, pool *pgxpool.Pool, engine *Engine, at time.Time) {
	t.Helper()
	clockReads(engine, at)
	member := issueRecord(t, pool, "LEGION-208")
	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		return engine.startPromotedOn(ctx, tx, *member, claim.RoleReviewer)
	})
}

func mergeStateUnknown(t *testing.T, apply func(string, intake.Fact) intake.Result) {
	t.Helper()
	apply("merge-state-unknown", intake.PullRequestMergeability{Repo: "sjawhar/legion", Number: 42, Base: "main", HeadSHA: headOne,
		Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateUnknown})
}

func TestAReviewFromBeforeAReadmissionAppliedBeforeThePromotionMovesNoCommit(t *testing.T) {
	t.Parallel()
	pool, engine, apply := reviewedChild(t)
	mergeStateUnknown(t, apply)
	entered := engine.now()
	readmitsTheTree(t, pool, engine, entered.Add(2*time.Hour))
	apply("late-approval", reviewAt(t, pool, 2, "approved", headOne, entered.Add(time.Hour)))
	if got := issuePhase(t, pool); got != phase.Reviewing {
		t.Fatalf("after the late approval the issue is in %s, want reviewing: the approval waits on GitHub's merge state", got)
	}
	if row := reviewerRow(t, pool); row.Decision == nil || row.Decision.State != "approved" || row.Decision.Head != headOne {
		t.Fatalf("after the late approval the reviewer's row holds the decision %+v, want the approval at %s: the review reached the write", row.Decision, headOne)
	}
	if got := reviewerRow(t, pool).ReviewedHead; got != "" {
		t.Fatalf("after the late approval the reviewer's row reads the reviewed commit %q, want none: the approval was submitted before the re-admission cleared the generation", got)
	}
	promotesTheReviewer(t, pool, engine, entered.Add(3*time.Hour))
	promoted := reviewerEntry(t, pool)
	if task := promoted.Entry.Task; !endsNamingNoCommit(task, promoted.Entry.Entry) {
		t.Fatalf("the promoted reviewer's first task = %q, want it to end naming no reviewed commit, then entry %d: the first review of the new generation reads the whole change",
			task, promoted.Entry.Entry)
	}
}

func TestACarriedReviewersReviewMovesTheCommitOnlyWhenItNamesThePromotionsEntry(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		names     string
		submitted time.Duration
		want      string
	}{
		{name: "a review of the entry before the promotion, timed after it", names: "before", submitted: 4 * time.Hour, want: headOne},
		{name: "a review of the promotion's entry, timed before it", names: "promoted", submitted: 2 * time.Hour, want: headTwo},
		{name: "a review of the first of two promotions whose task text is the same", names: "first", submitted: 5 * time.Hour, want: headOne},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool, engine, apply := reviewRoundOne(t)
			entered := engine.now()
			apply("request-changes-1", reviewAt(t, pool, 1, "changes_requested", headOne, reviewTestedAt))
			mergesForward(t, pool, engine, headOne, headTwo, reviewTestedAt.Add(time.Hour))
			backToReviewing(t, pool, engine, 2)
			before, beforeEntry := reviewerRow(t, pool), reviewerEntry(t, pool)
			if before.ReviewedHead != headOne {
				t.Fatalf("round 2's reviewer row reads the reviewed commit %q, want %s", before.ReviewedHead, headOne)
			}
			deliveredToCore(t, pool, engine, "LEGION-208")
			carried := issueRecord(t, pool, "LEGION-208")
			carried.Generation++
			seedAt(t, pool, *carried, phase.Reviewing)
			promotesTheReviewer(t, pool, engine, entered.Add(3*time.Hour))
			first := reviewerEntry(t, pool)
			entry := map[string]int64{"before": beforeEntry.Entry.Entry, "promoted": first.Entry.Entry, "first": first.Entry.Entry}[tc.names]
			if tc.names == "first" {
				deliveredToCore(t, pool, engine, "LEGION-208")
				promotesTheReviewer(t, pool, engine, entered.Add(4*time.Hour))
				second := reviewerEntry(t, pool)
				if first.Entry.Task != second.Entry.Task || second.Entry.Entry != first.Entry.Entry+1 {
					t.Fatalf("the two promotions wrote the tasks %q at entry %d and %q at entry %d, want one text at consecutive entries",
						first.Entry.Task, first.Entry.Entry, second.Entry.Task, second.Entry.Entry)
				}
			}
			review := reviewAt(t, pool, 2, "changes_requested", headTwo, entered.Add(tc.submitted))
			review.Submitted = submittedAt(reviewClaim, headTwo, entry)
			apply("request-changes-2", review)
			if got := issuePhase(t, pool); got != phase.Implementing {
				t.Fatalf("after the carried reviewer's request for changes the issue is in %s, want implementing: the review decides the round", got)
			}
			if got := reviewerRow(t, pool).ReviewedHead; got != tc.want {
				t.Fatalf("after the review of entry %d the reviewer's row reads the reviewed commit %q, want %q", entry, got, tc.want)
			}
		})
	}
}
