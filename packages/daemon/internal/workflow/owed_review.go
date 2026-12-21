package workflow

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/classify"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// OwedReview is what the review round of a task answers for an open entry debt of its reviewer
// whose own completion already stands on that entry: a technical handoff the reviewer gave and
// the daemon took, which ends the reviewer's turn but decides nothing by itself (JudgeOwedReview).
type OwedReview int

const (
	// OwedReviewUnjudged is the answer for a run the round does not stand at: not the open run of
	// the reviewer's own step where its task stands, or a joined reviewer whose report the join
	// already took. The round says nothing of its debt.
	OwedReviewUnjudged OwedReview = iota
	// OwedReviewWaits is a round that waits on something the reviewer does not give: a decisive
	// read of GitHub the completion deferred its notice to, a merge forward owed to another role, a
	// push on its way. The debt stays open, and the next entry sweep asks again.
	OwedReviewWaits
	// OwedReviewDone is a round the judgement moved (an approval or a request for changes that
	// ends it, or at a join the reviewer's report), or one whose decision stands and waits only on
	// evidence no reviewer gives (GitHub's merge state of an approved head, the attestation the
	// decision waits for): the reviewer's work is done, and its owed start is finished unrun.
	OwedReviewDone
	// OwedReviewResend is a round stuck on the reviewer: nothing decides the head it completed at,
	// or the approval it stands on is of other code. The reviewer's same entry is sent again, its
	// reason the one the round is stuck for.
	OwedReviewResend
)

// byOwedEntry is the summary of what the round's judgement of a reviewer's owed entry writes
// (settleRound's by): the entry sweep, which reads the debt the record already owes.
const byOwedEntry = "the entry sweep's read of the reviewer's owed entry"

// JudgeOwedReview has the review round of run's task judge the open entry debt of run, the open
// run of a reviewer whose completion already stands on that run's entry, before admission's entry
// sweep sends that entry again (admit's judgeOpenReviewEntry). The judgement is the round's own:
// the round of the task's own pull request and of its links (roundPullsOn, reviewRound), settled
// as every fact that can end it settles it (settleRound), with the round as it stands passed as
// its own before, so a round stuck as it was already told tells the architect nothing again. The
// SQL that staged the debt and the sweep that reads it judge nothing of the review.
//
// It answers only for run as the round reads its reviewer: the latest run of its place, still
// open, on the same claim, entry and pull request, the run of the step whose phases row the round
// judges (roleRowIn: at a join the reviewer's own member step, never the lead's), that row the
// same claim's completion at or after the run's start, and, at a join, the reviewer's report not
// yet taken (reviewerRunsAt). Any other run is OwedReviewUnjudged. The reason is the round's for
// OwedReviewResend, and "" for every other answer.
func (e *Engine) JudgeOwedReview(ctx context.Context, tx pgx.Tx, run record.Run) (OwedReview, string, error) {
	if run.Role != claim.RoleReviewer || run.Ref.Kind() != record.PlaceStep || run.Mark != record.RunOpen ||
		run.PullRequest == nil || run.Entry.Entry <= 0 {
		return OwedReviewUnjudged, "", nil
	}
	issue, err := e.store.Issue(ctx, tx, run.Ref.Issue())
	if err != nil || issue == nil || issue.Generation != run.Ref.Generation() || !record.InWorkflow(*issue) {
		return OwedReviewUnjudged, "", err
	}
	latest, found, err := e.store.LatestRun(ctx, tx, issue.Key, run.Ref.Place())
	if err != nil || !found || latest.Ref != run.Ref || latest.Mark != record.RunOpen || latest.Claim != run.Claim ||
		latest.Entry.Entry != run.Entry.Entry || !latest.PullRequest.Names(run.PullRequest.Repo, run.PullRequest.Number) {
		return OwedReviewUnjudged, "", err
	}
	s, err := e.scopeOf(ctx, tx, *issue, run.Ref.Task().String())
	if err != nil {
		return OwedReviewUnjudged, "", err
	}
	if !s.reviewRoundOpen() || s.hold() != nil {
		return OwedReviewUnjudged, "", nil
	}
	joined := s.walk.joinedPlace(claim.RoleReviewer)
	if joined > 0 && (joined != run.Ref.Position() || !s.reviewerRunsAt(s.at())) {
		return OwedReviewUnjudged, "", nil
	}
	reviewer, err := e.phaseRowOn(ctx, tx, *issue, s.walk, claim.RoleReviewer)
	if err != nil {
		return OwedReviewUnjudged, "", err
	}
	if !reviewer.Completed() || reviewer.Claim != run.Claim || reviewer.StepTask != run.Ref.Task().String() ||
		reviewer.StepPlace != run.Ref.Position() || reviewer.CompletedAt.Before(latest.StartedAt) {
		return OwedReviewUnjudged, "", nil
	}
	own, err := e.scopePullRequestRow(ctx, tx, s)
	if err != nil || own == nil || !run.PullRequest.Names(own.Repo, own.Number) {
		return OwedReviewUnjudged, "", err
	}
	pulls, err := e.roundPullsOn(ctx, tx, s, own)
	if err != nil {
		return OwedReviewUnjudged, "", err
	}
	r := e.reviewRound(s.roundAt(), reviewer, pulls)
	settled, err := e.settleRound(ctx, tx, s, reviewer, pulls, r, byOwedEntry)
	if err != nil {
		return OwedReviewUnjudged, "", err
	}
	if settled {
		return OwedReviewDone, "", nil
	}
	switch {
	case r.outcome == roundStuck && r.cause == stuckApprovedOtherCode:
		return OwedReviewResend, r.reason, nil
	case r.outcome == roundStuck && r.cause == stuckUndecided:
		// The round's own waits for an undecided round (settleReview): the reviewer's
		// completion deferred its notice to a read of GitHub, or the head it reviewed is
		// held in a conflict whose merge forward another role owes.
		stuck := pulls.own
		if r.other != nil {
			stuck = r.other
		}
		if deferredReviewOf(reviewer, stuck) != nil {
			return OwedReviewWaits, "", nil
		}
		if classify.ReviewedConflictingHead(&reviewer, stuck) {
			if _, owed := record.OwedMergeForward(*stuck, s.issue, nil, s.at()); owed {
				return OwedReviewWaits, "", nil
			}
		}
		return OwedReviewResend, r.reason, nil
	case r.outcome == roundStuck && r.cause == stuckMergeState, r.waitsOnMergeState,
		r.outcome == roundApproved, r.outcome == roundRejected:
		// The decision stands and waits only on what no reviewer gives: GitHub's merge state of
		// the approved head, or the attestation the decision waits for (settleReview).
		return OwedReviewDone, "", nil
	}
	return OwedReviewWaits, "", nil
}
