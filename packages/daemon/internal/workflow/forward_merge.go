package workflow

import (
	"context"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// readForwardMerge queues, after a synchronize or a changed-head reopen that leaves the head pr's
// review approved behind (approvedHead), the read of whether every commit pr's new head adds over
// that head and its base lacks merges the base forward, wherever s's task stands at its reviewer's
// step or after it (approvalCarries). Until the read answers, the approval waits rather than being
// set aside (classify.ApprovalSetAside), and an answer that carries makes it stand at the new head
// (classify.ApprovalStands). A head with no approval behind it, the approved head itself and a pull
// request that names no base read nothing. It follows mergeForwardLanded, whose ask and messages it
// leaves as they are. A later read replaces the pending identity, so an in-flight old answer
// cannot apply.
func (e *Engine) readForwardMerge(ctx context.Context, tx pgx.Tx, s TaskScope, pr *record.PullRequest) error {
	if pr.State != record.PullRequestOpen || pr.HeadSHA == "" || pr.Base == "" || !approvalCarries(s) {
		return nil
	}
	if lingers, err := record.TreeLingers(ctx, e.store, tx, s.issue.Tree); err != nil || lingers {
		return err
	}
	from, err := e.approvedHead(ctx, tx, s, *pr)
	if err != nil || from == "" || from == pr.HeadSHA {
		return err
	}
	read := record.ForwardMergeRead{ID: uuid.NewString(), Generation: s.issue.Generation, Task: pr.Task,
		Repo: pr.Repo, Number: pr.Number, BaseBranch: pr.Base, From: from, Head: pr.HeadSHA}
	pr.ForwardRead = &record.ForwardRead{ForwardMergeRead: read}
	if err := e.putPullRequest(ctx, tx, *pr); err != nil {
		return err
	}
	return e.enqueue(ctx, tx, s.issue.Key, read)
}

// approvalCarries says whether s's task stands where a merge of the base forward carries its
// review's approval: at its reviewer's step or a place after it, its retro and its merge included,
// a hold counting as the place it is held from. Before that step no approval of the task's work
// stands to carry.
func approvalCarries(s TaskScope) bool {
	review, reviewed := s.walk.placeOfRole(claim.RoleReviewer)
	place, placed := s.walk.placeIn(s.placedAt())
	return reviewed && placed && place.Rank() >= review.Rank()
}

// approvedHead is the head the review of pr's round approved, "" for none: the decision on the
// reviewer's row for the task's own pull request, and for a pull request the issue links the
// decision it holds of its own (record.PullRequest.ReviewDecision), as the round judges each
// (reviewRound). Who approved is the round's to weigh; the read asks only what the commits since
// that head are.
func (e *Engine) approvedHead(ctx context.Context, tx pgx.Tx, s TaskScope, pr record.PullRequest) (string, error) {
	decision := pr.ReviewDecision
	own := !pr.Linked
	if !own {
		ownPR, err := e.scopePullRequestRow(ctx, tx, s)
		if err != nil {
			return "", err
		}
		own = e.roundsOwn(ownPR, pr)
	}
	if own {
		reviewer, err := e.phaseRowOn(ctx, tx, s.issue, s.walk, claim.RoleReviewer)
		if err != nil {
			return "", err
		}
		decision = reviewer.Decision
	}
	if decision == nil || decision.State != "approved" {
		return "", nil
	}
	return decision.Head, nil
}

// forwardMergeComputed records the answer of a read the record still owes (forwardMergeReadAt),
// once: a completed read is immutable. The answer can make the approval stand at the head or set
// it aside, so the task's review round, where it stands in reviewing, is judged again on it
// (reaskRound): a carried approval waits on GitHub's answer for the head, its own checks
// included, and a set-aside one is told stuck. It queues no message and moves nothing anywhere
// else, and the merge-forward ask is left as it is.
func (e *Engine) forwardMergeComputed(ctx context.Context, tx pgx.Tx, fact intake.ForwardMergeComputed) (intake.Result, error) {
	pr, s, err := forwardMergeReadAt(ctx, e.store, tx, e.store.TaskPullRequests, fact.Issue, fact.Read)
	if err != nil {
		return intake.Result{}, err
	}
	if pr == nil {
		e.logOnCommit(ctx, "workflow: a forward-merge answer no longer applies; the read it answers was superseded or answered, or its task left the review",
			"issue", fact.Issue, "pullRequest", fact.Read.Number, "read", fact.Read.ID, "head", fact.Read.Head)
		return intake.Result{}, nil
	}
	prior := *pr
	read := *pr.ForwardRead
	read.Answer = &fact.Answer
	pr.ForwardRead = &read
	if err := e.putPullRequest(ctx, tx, *pr); err != nil {
		return intake.Result{}, err
	}
	return intake.Result{}, e.reaskRound(ctx, tx, s, pr, prior, byForwardMerge)
}

// ForwardMergeReadAt is the executor's read-only fence for a queued forward-merge read. It loads
// each task's pull request as its row alone (record.Store.TaskPullRequestRows), since the executor
// writes nothing of the pull request back, and rejects closed, moved-away, superseded and answered
// reads, including an ABA return to the same head.
func ForwardMergeReadAt(ctx context.Context, store record.Store, tx pgx.Tx, key string, row record.ForwardMergeRead) (*record.PullRequest, error) {
	pr, _, err := forwardMergeReadAt(ctx, store, tx, store.TaskPullRequestRows, key, row)
	return pr, err
}

// forwardMergeReadAt is the common fence for ForwardMergeReadAt (read-only, TaskPullRequestRows)
// and Engine.forwardMergeComputed (which writes the pull request back, TaskPullRequests), with the
// scope of the pull request's task. The read is owed while its task stands where a merge of the
// base carries an approval (approvalCarries) in a tree that does not linger. The read names its
// pull request by repository and number, so a linked pull request of another repository that
// carries the same number is never the row the read is about.
func forwardMergeReadAt(ctx context.Context, store record.Store, tx pgx.Tx,
	rows func(context.Context, pgx.Tx, string) ([]record.PullRequest, error),
	key string, row record.ForwardMergeRead) (*record.PullRequest, TaskScope, error) {
	issue, err := store.Issue(ctx, tx, key)
	if err != nil || issue == nil || issue.Generation != row.Generation {
		return nil, TaskScope{}, err
	}
	prs, err := rows(ctx, tx, key)
	if err != nil {
		return nil, TaskScope{}, err
	}
	at := slices.IndexFunc(prs, func(pr record.PullRequest) bool {
		return pr.Number == row.Number && pr.Repo == row.Repo
	})
	if at < 0 {
		return nil, TaskScope{}, nil
	}
	pr := &prs[at]
	if pr.State != record.PullRequestOpen || pr.Task != row.Task || pr.Base != row.BaseBranch ||
		pr.HeadSHA != row.Head || pr.ForwardRead == nil {
		return nil, TaskScope{}, nil
	}
	if read := pr.ForwardRead; read.ForwardMergeRead != row || read.Answer != nil {
		return nil, TaskScope{}, nil
	}
	s, err := pullRequestScope(ctx, store, tx, *issue, *pr)
	if err != nil || !approvalCarries(s) {
		return nil, TaskScope{}, err
	}
	if lingers, err := record.TreeLingers(ctx, store, tx, issue.Tree); err != nil || lingers {
		return nil, TaskScope{}, err
	}
	return pr, s, nil
}
