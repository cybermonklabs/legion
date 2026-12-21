package workflow

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// LEGION-208 stands in its first review round (reviewRoundOne), its pull request at headOne, its
// reviewer's run at the round's entry, its reviewer not yet completed. The review App posts the
// reviewer's own approval of headOne, submitted at that entry, the review that moves the commit
// the review history holds as read (the next round's baseline) where GitHub decides the step
// (recordReview). Where the base of the task's branch holds headOne, the task's work is on main and
// the reviewer's report alone decides its step (githubDecides): its own review on GitHub is no
// report, so it moves no reviewed commit. The reviewer then completes, naming headTwo, and the
// review history takes the commit from that accepted report: a maintainer's comment settles the
// round, the issue moves on, and the reviewer's row reads headTwo as reviewed. The control keeps
// the work off main: GitHub decides, and the reviewer's own approval moves the reviewed commit to
// headOne, as it does today.
//
// The fault it catches is a GitHub review of work on main moving the reviewed commit before, or
// instead of, the report that decides the step.
func TestAReviewOfWorkOnMainTakesItsHistoryFromTheReport(t *testing.T) {
	t.Parallel()
	for _, onBase := range []bool{true, false} {
		name := "its passed head on the base"
		if !onBase {
			name = "control: no answer of the read of the base"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool, _, apply := reviewRoundOne(t)
			if onBase {
				seedRecord(t, pool, func(tx pgx.Tx) error {
					ctx, records := t.Context(), record.NewStore()
					generation, task, err := countedTask(ctx, tx, "LEGION-208")
					if err != nil {
						return err
					}
					if err := records.SetPassedHead(ctx, tx, "LEGION-208", generation, task, headOne); err != nil {
						return err
					}
					wrote, err := records.SetPassedHeadOnBase(ctx, tx, "LEGION-208", generation, task, headOne)
					if err == nil && !wrote {
						t.Fatalf("the base ancestry of %s at %s was not recorded", task, headOne)
					}
					return err
				})
			}
			apply("reviewers-own-approval", reviewAt(t, pool, 1, "approved", headOne, time.Time{}))
			reviewed := reviewerRow(t, pool).ReviewedHead
			if !onBase {
				if reviewed != headOne {
					t.Fatalf("with the work off main, after the reviewer's own approval the reviewed commit is %q, want %s: GitHub decides", reviewed, headOne)
				}
				return
			}
			if reviewed != "" {
				t.Fatalf("with the work on main, after the reviewer's own approval before its completion the reviewed commit is %q, want none: "+
					"no review on GitHub decides the step, so none moves its history", reviewed)
			}
			row := reviewerRow(t, pool)
			row.HandoffCommit, row.HandoffRecord, row.HandoffVersion, row.Summary, row.CompletedAt = headTwo, "review-1", 1, "reviewed", stepClock
			seedPhase(t, pool, row)
			apply("a-note", intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: 9, State: "commented",
				CommitID: headOne, HeadSHA: headOne, Author: "maintainer", AuthorCanWrite: true, Body: "a note"})
			if got := issuePhase(t, pool); got == phase.Reviewing {
				t.Fatalf("after the reviewer's report the issue is in %s, want it moved on: the report decides", got)
			}
			if reviewed := reviewerRow(t, pool).ReviewedHead; reviewed != headTwo {
				t.Fatalf("after the reviewer's report the reviewed commit is %q, want %s: the accepted report's", reviewed, headTwo)
			}
		})
	}
}
