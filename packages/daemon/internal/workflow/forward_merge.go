package workflow

import (
	"context"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// readForwardMerge gives every new merging head its own durable decision, including
// pushes for which the daemon never asked for a forward merge.
func (e *Engine) readForwardMerge(ctx context.Context, tx pgx.Tx, s TaskScope, pr *record.PullRequest, oldHead string) error {
	if lingers, err := record.TreeLingers(ctx, e.store, tx, s.issue.Tree); err != nil || lingers {
		return err
	}
	var earlier []record.LandedMergeForward
	why := record.ConflictWhy("")
	if previous := pr.MergeForward; previous != nil {
		earlier = previous.Earlier
		why = previous.Why
		if previous.Landed != "" {
			earlier = append(slices.Clip(earlier), record.LandedMergeForward{Head: previous.Head, Landed: previous.Landed})
		}
	}
	base := pr.Base
	if base == "" {
		base = s.issue.DefaultBranch
	}
	next := record.MergeForward{Head: oldHead, Landed: pr.HeadSHA, Base: base, Role: claim.RoleMerger,
		Phase: phase.Merging, Why: why, AskedAt: e.now(), Earlier: earlier}
	if previous := pr.MergeForward; previous != nil && previous.Landed == "" && previous.Head == oldHead {
		next = *previous
		next.Landed = pr.HeadSHA
	}
	next.Read = &record.ForwardRead{}
	pr.MergeForward = &next
	if err := e.putPullRequest(ctx, tx, *pr); err != nil {
		return err
	}
	return e.enqueue(ctx, tx, s.issue.Key, record.ForwardMergeRead{Number: pr.Number, OldHead: oldHead, Head: pr.HeadSHA})
}

func (e *Engine) forwardMergeComputed(ctx context.Context, tx pgx.Tx, fact intake.ForwardMergeComputed) (intake.Result, error) {
	issue, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil || issue == nil || !record.StandsIn(*issue, phase.Merging) {
		return intake.Result{}, err
	}
	prs, err := e.store.TaskPullRequests(ctx, tx, issue.Key)
	if err != nil {
		return intake.Result{}, err
	}
	pr := pullRequestNumbered(prs, fact.Number)
	if !forwardReadAt(pr, fact.OldHead, fact.Head) || pr.MergeForward.Read.State != "" {
		return intake.Result{}, nil
	}
	if lingers, err := record.TreeLingers(ctx, e.store, tx, issue.Tree); err != nil || lingers {
		return intake.Result{}, err
	}
	step := record.MergeForwardLanded
	pr.MergeForward.Read.State = record.ForwardClean
	if !fact.Clean {
		pr.MergeForward.Read.State = record.ForwardNeedsReview
		step = record.MergeForwardWait
	}
	if err := e.putPullRequest(ctx, tx, *pr); err != nil {
		return intake.Result{}, err
	}
	if err := e.enqueue(ctx, tx, issue.Key, mergeForwardMessageOf(*issue, *pr, claim.RoleMerger, step, pr.MergeForward.Why)); err != nil {
		return intake.Result{}, err
	}
	if fact.Clean {
		return intake.Result{}, nil
	}
	token, session, err := e.reviewersClaim(ctx, tx, *issue)
	if err != nil {
		return intake.Result{}, err
	}
	claims, err := e.store.RoleClaims(ctx, tx, []claim.Token{token})
	if err != nil {
		return intake.Result{}, err
	}
	held := claims[token]
	message := mergeForwardMessageOf(*issue, *pr, claim.RoleReviewer, record.MergeForwardReview, pr.MergeForward.Why)
	if session == "" || held == nil || supervise.FailedOrRetired(held.State) {
		// Kept publication cannot start a role that has never had a claim. The start's task is
		// the read's only assignment: a kept copy beside it would reach the started reviewer a
		// second time, or end undelivered and queue a second start.
		start := record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleReviewer, Claim: token,
			Generation: issue.Generation, Task: message.Message(issue.Key, pr.Repo),
			ForwardRead: &record.ForwardMergeRead{Number: pr.Number, OldHead: fact.OldHead, Head: fact.Head}}
		return intake.Result{}, e.enqueue(ctx, tx, issue.Key, start)
	}
	return intake.Result{}, e.enqueue(ctx, tx, issue.Key, message)
}

func forwardReadAt(pr *record.PullRequest, oldHead, head string) bool {
	return pr != nil && pr.State == record.PullRequestOpen && pr.HeadSHA == head && pr.MergeForward != nil &&
		pr.MergeForward.Head == oldHead && pr.MergeForward.Landed == head && pr.MergeForward.Read != nil
}

// approveForwardMerge is deliberately separate from DecidesRound: repository
// writers may decide an ordinary round but cannot replace this reviewer session.
// Only the registered reviewer's review of the read's own head is ordered, so a
// review by another author, another session or of another head cannot make that
// reviewer's approval look old. A newer review of any state by that reviewer
// still fences an older approval. One write stores the order and any approval.
func (e *Engine) approveForwardMerge(ctx context.Context, tx pgx.Tx, s TaskScope, pr *record.PullRequest, review intake.PullRequestReview) error {
	m := pr.MergeForward
	if m == nil || !forwardReadAt(pr, m.Head, pr.HeadSHA) {
		return nil
	}
	_, session, err := e.reviewersClaim(ctx, tx, s.issue)
	if err != nil {
		return err
	}
	if !e.byReviewer(review, session) || review.LegionHead() != pr.HeadSHA || (review.HeadSHA != "" && review.HeadSHA != pr.HeadSHA) ||
		!orderReview(pr, review) {
		return nil
	}
	if !strings.EqualFold(review.State, "approved") || m.Read.State != record.ForwardNeedsReview {
		return e.putReviewOrder(ctx, tx, pr, review)
	}
	lingers, err := record.TreeLingers(ctx, e.store, tx, s.issue.Tree)
	if err != nil {
		return err
	}
	if lingers {
		return e.putReviewOrder(ctx, tx, pr, review)
	}
	m.Read.State, m.Read.Session = record.ForwardApproved, session
	if err := e.putPullRequest(ctx, tx, *pr); err != nil {
		return err
	}
	return e.enqueue(ctx, tx, s.issue.Key, mergeForwardMessageOf(s.issue, *pr, claim.RoleMerger, record.MergeForwardApproved, m.Why))
}
