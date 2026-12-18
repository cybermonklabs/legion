package workflow

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/classify"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// Merge-state stalls (dispatch://INFRA-6565 R4 gaps 3 to 5) are the answers about merging a head
// that leave it stuck with nothing on the way to change them, told to the phase owner as held
// stall notices in every phase, not only an approved review round:
//
//   - mergeable-null: GitHub answered `mergeable` null on reads that outlived its computation
//     (classify.NullOutlived, the rule an approved round is told by);
//   - merge-state-unread: every read of the head has failed for record.MergeStallBound since the
//     first (record.MergeStall.UnreadSince), which says the daemon could not read it, not that
//     GitHub answered null;
//   - merge-evidence-incomplete: GitHub computed whether the head merges but every answer for the
//     bound since the first left out what decides it (classify.MergeAnswerIncomplete).
//
// A read that answers resolves the unread stall, a computed answer the null one, and a complete
// answer the incomplete one; a failed read leaves the null and incomplete evidence as it stood.
// Each opens with a merge-bound row due at its bound (armMergeBound), which applies
// intake.MergeStateBound then, so the stall is told at its bound though no read and no other fact
// comes. The architect's review-stuck notice of an approved round is unchanged.

// armMergeBound queues the merge-bound read of pr's head due at, unless one of that head and time
// is queued: each bound of each episode is one row, and a bound row that runs while another stall
// stands arms that one's bound again (mergeStall).
func (e *Engine) armMergeBound(ctx context.Context, tx pgx.Tx, pr *record.PullRequest, at time.Time) error {
	if queued, err := e.store.QueuedStallRead(ctx, tx, pr.Issue, record.StallReadMergeBound, pr.HeadSHA, at, "", 0); err != nil || queued {
		return err
	}
	return e.enqueueAt(ctx, tx, pr.Issue, record.StallRead{What: record.StallReadMergeBound, Number: pr.Number, Head: pr.HeadSHA, Since: at}, at)
}

// mergeStall decides each merge-state stall of issue's pull request at its recorded head at the
// workflow's clock, after a read, a failed read or a bound: it tells each that has outlived its
// bound, resolves each that no longer stands, and arms the bound of each that stands untold.
func (e *Engine) mergeStall(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
	pr, err := e.store.PullRequestRow(ctx, tx, issue.Key)
	if err != nil || !stallOwed(issue, pr) {
		return err
	}
	now := e.now().UTC()
	var due []time.Time
	switch {
	case pr.Mergeability == record.MergeabilityUnknown && classify.NullMergeableStanding(*pr):
		if classify.NullOutlived(*pr, now) {
			if err := e.tellStall(ctx, tx, issue, record.StallMergeableNull, "", fmt.Sprintf(
				"GitHub has answered `mergeable` null for head %s of pull request https://github.com/%s/pull/%d on %d read(s) since %s: it has not computed whether the head merges into its base. "+
					"The daemon reads it again; a push of the head, or of its base, usually makes GitHub compute it.",
				pr.HeadSHA, pr.Repo, pr.Number, pr.NullMergeableReads, pr.NullMergeableSince.UTC().Format(time.RFC3339))); err != nil {
				return err
			}
		} else {
			due = append(due, pr.NullMergeableSince.Add(classify.NullMergeableTellAfter))
		}
	case pr.Mergeability == record.MergeabilityMergeable || pr.Mergeability == record.MergeabilityConflicting:
		if err := e.resolveStall(ctx, tx, issue, record.StallMergeableNull, ""); err != nil {
			return err
		}
	}
	stall := pr.MergeStall
	if !stall.UnreadSince.IsZero() {
		if !now.Before(stall.UnreadSince.Add(record.MergeStallBound)) {
			if err := e.tellStall(ctx, tx, issue, record.StallMergeStateUnread, "", fmt.Sprintf(
				"The daemon could not read the merge state of head %s of pull request https://github.com/%s/pull/%d from GitHub since %s: %s. "+
					"This is no answer of GitHub's about the head; check GitHub's status and the pull request yourself. The daemon goes on reading.",
				pr.HeadSHA, pr.Repo, pr.Number, stall.UnreadSince.UTC().Format(time.RFC3339), stall.Unread)); err != nil {
				return err
			}
		} else {
			due = append(due, stall.UnreadSince.Add(record.MergeStallBound))
		}
	}
	if !stall.IncompleteSince.IsZero() {
		if !now.Before(stall.IncompleteSince.Add(record.MergeStallBound)) {
			if err := e.tellStall(ctx, tx, issue, record.StallMergeEvidenceIncomplete, "", fmt.Sprintf(
				"GitHub answers head %s of pull request https://github.com/%s/pull/%d %s, %s, without %s, on every read since %s, so the daemon cannot tell what holds it. "+
					"Read the pull request on GitHub: its checks, its review requests and its branch rules.",
				pr.HeadSHA, pr.Repo, pr.Number, pr.MergeState, pr.Mergeability, missingEvidence(*pr), stall.IncompleteSince.UTC().Format(time.RFC3339))); err != nil {
				return err
			}
		} else {
			due = append(due, stall.IncompleteSince.Add(record.MergeStallBound))
		}
	}
	for _, at := range due {
		if err := e.armMergeBound(ctx, tx, pr, at); err != nil {
			return err
		}
	}
	return e.approvedHeadBlockers(ctx, tx, issue, pr)
}

// approvedHeadBlockers tells the phase owner, in any phase, of a concrete reason GitHub will not
// merge a head the reviewer's approval stands on (dispatch://INFRA-6565 R4 gap 6): `behind` and
// `draft` (record.StallMergeState), and a complete `blocked` answer with a review request open
// (record.StallReviewRequested). An approval of another head is no approval of this one. A plain
// `blocked` answer is no such reason, and the round's own rule (classify.MergeOutcomeOf) is
// unchanged. Each is resolved only by an answer that settles it - a computed state that is not
// it, a complete count of no request - or by the approval no longer standing; a null read between
// two `behind` answers resolves nothing, so `behind` is told once.
func (e *Engine) approvedHeadBlockers(ctx context.Context, tx pgx.Tx, issue record.Issue, pr *record.PullRequest) error {
	reviewer, err := e.phaseRow(ctx, tx, issue.Key, claim.RoleReviewer)
	if err != nil {
		return err
	}
	approved := reviewer.Decision != nil && reviewer.Decision.State == "approved" && classify.ApprovalStands(*pr, reviewer.Decision.Head)
	computed := pr.Mergeability == record.MergeabilityMergeable || pr.Mergeability == record.MergeabilityConflicting
	link := fmt.Sprintf("https://github.com/%s/pull/%d", pr.Repo, pr.Number)
	for _, state := range []record.MergeState{record.MergeStateBehind, record.MergeStateDraft} {
		switch {
		case approved && pr.MergeState == state:
			if err := e.tellStall(ctx, tx, issue, record.StallMergeState, string(state), fmt.Sprintf(
				"The approved head %s of pull request %s is %s, so GitHub will not merge it. %s",
				pr.HeadSHA, link, state, blockerAction(state))); err != nil {
				return err
			}
		case !approved || (computed && pr.MergeState != record.MergeStateUnknown):
			if err := e.resolveStall(ctx, tx, issue, record.StallMergeState, string(state)); err != nil {
				return err
			}
		}
	}
	complete := pr.MergeState == record.MergeStateBlocked && classify.EvidenceStands(*pr) && pr.ReviewsRequested != nil
	switch {
	case approved && complete && *pr.ReviewsRequested > 0:
		return e.tellStall(ctx, tx, issue, record.StallReviewRequested, "", fmt.Sprintf(
			"GitHub holds %d review request(s) open on the approved head %s of pull request %s, so it will not merge it: a review it asked a person, a team or a code owner for and that is not given yet. "+
				"Ask for that review, or tell the architect who should give it.", *pr.ReviewsRequested, pr.HeadSHA, link))
	case !approved || complete || (computed && pr.MergeState != record.MergeStateBlocked && pr.MergeState != record.MergeStateUnknown):
		return e.resolveStall(ctx, tx, issue, record.StallReviewRequested, "")
	}
	return nil
}

// blockerAction is what clears state on an approved head.
func blockerAction(state record.MergeState) string {
	if state == record.MergeStateDraft {
		return "Mark the pull request ready for review."
	}
	return "Merge its base into it (the base branch requires the head to be current), then push."
}

// missingEvidence names what an incomplete answer left out (classify.MergeAnswerIncomplete).
func missingEvidence(pr record.PullRequest) string {
	switch {
	case pr.MergeState == record.MergeStateUnknown:
		return "a merge state"
	case pr.HeadChecks == record.HeadChecksUnread && pr.ReviewsRequested == nil:
		return "the rollup of its checks or the count of its review requests"
	case pr.HeadChecks == record.HeadChecksUnread:
		return "the rollup of its checks"
	}
	return "the count of its review requests"
}

// mergeStallAfterRead updates the merge-stall state after a read of pr's head that answered (the
// fact mergeability applied): it ends the unread interval, opens or ends the incomplete one, and
// decides each stall (mergeStall). A fact that carries no read time read no GitHub, so it changes
// neither interval, and only decides.
func (e *Engine) mergeStallAfterRead(ctx context.Context, tx pgx.Tx, issue record.Issue, pr *record.PullRequest, read bool) error {
	if !stallOwed(issue, pr) {
		return nil
	}
	if !read {
		return e.mergeStall(ctx, tx, issue)
	}
	stall := pr.MergeStall
	stall.UnreadSince, stall.Unread = time.Time{}, ""
	if computed := pr.Mergeability == record.MergeabilityMergeable || pr.Mergeability == record.MergeabilityConflicting; computed && classify.MergeAnswerIncomplete(*pr) {
		if stall.IncompleteSince.IsZero() {
			stall.IncompleteSince = pr.StateReadAt
		}
	} else {
		stall.IncompleteSince = time.Time{}
	}
	if stall != pr.MergeStall {
		if err := e.store.PutMergeStall(ctx, tx, pr.Issue, pr.HeadSHA, stall); err != nil {
			return err
		}
	}
	if stall.UnreadSince.IsZero() {
		if err := e.resolveStall(ctx, tx, issue, record.StallMergeStateUnread, ""); err != nil {
			return err
		}
	}
	if stall.IncompleteSince.IsZero() {
		if err := e.resolveStall(ctx, tx, issue, record.StallMergeEvidenceIncomplete, ""); err != nil {
			return err
		}
	}
	return e.mergeStall(ctx, tx, issue)
}

// mergeStallAfterFailure opens the unread interval of pr's head at the first failed read, keeps its
// start across later failures, and decides each stall (mergeStall).
func (e *Engine) mergeStallAfterFailure(ctx context.Context, tx pgx.Tx, issue record.Issue, pr *record.PullRequest, failure string) error {
	if !stallOwed(issue, pr) {
		return nil
	}
	stall := pr.MergeStall
	if stall.UnreadSince.IsZero() {
		stall.UnreadSince = e.now().UTC()
	}
	if failure != "" {
		stall.Unread = failure
	}
	if stall != pr.MergeStall {
		if err := e.store.PutMergeStall(ctx, tx, pr.Issue, pr.HeadSHA, stall); err != nil {
			return err
		}
	}
	return e.mergeStall(ctx, tx, issue)
}

// mergeStateBound decides the merge-state stalls of the bound's head at its bound
// (intake.MergeStateBound): a bound of a head the record no longer holds decides nothing.
func (e *Engine) mergeStateBound(ctx context.Context, tx pgx.Tx, fact intake.MergeStateBound) (intake.Result, error) {
	issue, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil || issue == nil {
		return intake.Result{}, err
	}
	pr, err := e.store.PullRequestRow(ctx, tx, fact.Issue)
	if err != nil || pr == nil || pr.HeadSHA != fact.Head || pr.Number != fact.Number {
		return intake.Result{}, err
	}
	return intake.Result{}, e.mergeStall(ctx, tx, *issue)
}
