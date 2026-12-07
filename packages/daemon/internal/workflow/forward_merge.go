package workflow

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// readForwardMerge records the read in Git of pr's head, just pushed over oldHead by a synchronize
// (pullRequestSynchronized) or by a reopen at a head pushed while pr was closed
// (pullRequestOpened), where the issue of s stands in merging and pr is open: it writes the read
// pending on the record's merge forward (record.MergeForward.Read, a ForwardRead of the two heads)
// and queues the read itself (record.ForwardMergeRead), which the daemon's outbox runs outside
// the fact's transaction and answers with intake.ForwardMergeComputed (forwardMergeComputed). A
// read of an earlier head is replaced, so its answer, when it comes, writes nothing. A tree that
// lingers (record.TreeLingers, where every role is suspended) records and queues nothing.
//
// It runs after mergeForwardLanded and changes nothing that one recorded or told: a head pushed
// over an ask leaves the ask, its landing and the landed message as they stood, the read beside
// them, and a head pushed with no ask gets a record that holds the read alone and names no head,
// which asks nothing (record.MergeForward.Asks), so no reader of an ask, of its landing or of its
// hold reads one there (mergedForwardHead and the merger's task, the completion fence, the hold).
// The read itself tells no role and moves nothing.
func (e *Engine) readForwardMerge(ctx context.Context, tx pgx.Tx, s TaskScope, pr *record.PullRequest, oldHead string) error {
	if !record.StandsIn(s.issue, phase.Merging) || pr.State != record.PullRequestOpen || oldHead == "" || oldHead == pr.HeadSHA {
		return nil
	}
	if lingers, err := record.TreeLingers(ctx, e.store, tx, s.issue.Tree); err != nil || lingers {
		return err
	}
	// A new value rather than a change of the one the record holds, since a copy of the pull
	// request shares it.
	read := &record.ForwardRead{OldHead: oldHead, Head: pr.HeadSHA}
	next := record.MergeForward{Read: read}
	if pr.MergeForward != nil {
		next = *pr.MergeForward
		next.Read = read
	}
	pr.MergeForward = &next
	if err := e.putPullRequest(ctx, tx, *pr); err != nil {
		return err
	}
	if err := e.enqueue(ctx, tx, s.issue.Key, record.ForwardMergeRead{Number: pr.Number, OldHead: oldHead, Head: pr.HeadSHA}); err != nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: a head pushed in merging is read in Git", "issue", s.issue.Key, "tree", s.issue.Tree,
		"pullRequest", pr.Number, "oldHead", oldHead, "head", pr.HeadSHA, "asked", next.Asks())
	return nil
}

// forwardMergeComputed writes what Git showed of a head pushed in merging
// (intake.ForwardMergeComputed) on the record's read of it: record.ForwardClean for a clean
// forward merge, and record.ForwardNeedsReview for any other head and for a read that failed. It
// writes only while the issue stands in merging, its tree does not linger, and the pull request
// the fact names is open at the fact's head with the read of the fact's two heads still pending
// (forwardReadAt): a read of a head the pull request has moved past, a read an ask replaced, and
// a read already answered, by the same fact applied again, write nothing.
//
// It does nothing else: the result is a record for a later reader, and it sends no message,
// starts no role, moves no phase and changes no task, so the merger's task and every reader of the
// record's ask answer as they did before it.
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
	if read := forwardReadAt(pr, fact.OldHead, fact.Head); read == nil || read.State != "" {
		return intake.Result{}, nil
	}
	if lingers, err := record.TreeLingers(ctx, e.store, tx, issue.Tree); err != nil || lingers {
		return intake.Result{}, err
	}
	state := record.ForwardNeedsReview
	if fact.Clean {
		state = record.ForwardClean
	}
	// New values rather than changes of the ones the record holds, since a copy of the pull
	// request shares them.
	decided := *pr.MergeForward
	decided.Read = &record.ForwardRead{OldHead: fact.OldHead, Head: fact.Head, State: state}
	pr.MergeForward = &decided
	if err := e.putPullRequest(ctx, tx, *pr); err != nil {
		return intake.Result{}, err
	}
	e.logOnCommit(ctx, "workflow: Git read a head pushed in merging", "issue", issue.Key, "tree", issue.Tree,
		"pullRequest", pr.Number, "oldHead", fact.OldHead, "head", fact.Head, "state", state)
	return intake.Result{}, nil
}

// ForwardMergeReadAt reads in tx what the outbox's read in Git of a head pushed in merging
// (record.ForwardMergeRead) of issue key reads with: the issue and the pull request the row names
// by its number, among each task's (mergeForwardPullRequest), while the issue stands in merging
// and the record's read of the row's two heads is still pending (forwardReadAt), the rule its fact
// is written by (forwardMergeComputed). It answers neither where the row reads nothing: the pull
// request moved past the row's head, an ask replaced the read, or the read was answered. The
// daemon's executor is its one caller (the daemon's forwardMergeRead), so no Git read is made of a
// head whose answer would write nothing. The pull request is its row alone
// (record.Store.TaskPullRequestRows): the executor names its repository and writes nothing of it.
func ForwardMergeReadAt(ctx context.Context, store record.Store, tx pgx.Tx, key string, row record.ForwardMergeRead) (*record.Issue, *record.PullRequest, error) {
	issue, err := store.Issue(ctx, tx, key)
	if err != nil || issue == nil || !record.StandsIn(*issue, phase.Merging) {
		return nil, nil, err
	}
	pr, err := mergeForwardPullRequest(ctx, tx, store.TaskPullRequestRows, key, row.Number)
	if err != nil {
		return nil, nil, err
	}
	if read := forwardReadAt(pr, row.OldHead, row.Head); read == nil || read.State != "" {
		return nil, nil, nil
	}
	return issue, pr, nil
}

// forwardReadAt is the read pr's record holds of head, pushed over oldHead
// (record.MergeForward.Read), while pr is open and stands at head, and nil otherwise.
func forwardReadAt(pr *record.PullRequest, oldHead, head string) *record.ForwardRead {
	if pr == nil || pr.State != record.PullRequestOpen || pr.HeadSHA != head || pr.MergeForward == nil {
		return nil
	}
	if read := pr.MergeForward.Read; read != nil && read.OldHead == oldHead && read.Head == head {
		return read
	}
	return nil
}
