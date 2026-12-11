package workflow

import (
	"context"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// readForwardMerge follows mergeForwardLanded on a synchronize or changed-head reopen. It keeps
// that handler's ask, messages and ordering intact, and queues only the new record-only read.
// A later observation replaces the pending identity, so an in-flight old answer cannot apply.
func (e *Engine) readForwardMerge(ctx context.Context, tx pgx.Tx, s TaskScope, pr *record.PullRequest) error {
	if !record.StandsIn(s.issue, phase.Merging) || pr.State != record.PullRequestOpen || pr.HeadSHA == "" {
		return nil
	}
	if lingers, err := record.TreeLingers(ctx, e.store, tx, s.issue.Tree); err != nil || lingers {
		return err
	}
	reviewer, err := e.phaseRowOn(ctx, tx, s.issue, s.walk, claim.RoleReviewer)
	if err != nil {
		return err
	}
	from := ""
	if decision := reviewer.Decision; decision != nil && decision.State == "approved" &&
		(!decision.Person || reviewer.Completed() && reviewer.HandoffCommit == decision.Head) {
		from = decision.Head
	}
	read := record.ForwardMergeRead{ID: uuid.NewString(), Generation: s.issue.Generation, Task: pr.Task,
		Repo: pr.Repo, Number: pr.Number, BaseBranch: pr.Base, From: from, Head: pr.HeadSHA}
	pr.ForwardRead = &record.ForwardRead{ForwardMergeRead: read}
	if err := e.putPullRequest(ctx, tx, *pr); err != nil {
		return err
	}
	return e.enqueue(ctx, tx, s.issue.Key, read)
}

// forwardMergeComputed records the answer alone. In particular it queues no message, starts no
// role, changes no approval and moves no workflow state. A completed observation is immutable.
func (e *Engine) forwardMergeComputed(ctx context.Context, tx pgx.Tx, fact intake.ForwardMergeComputed) (intake.Result, error) {
	pr, err := forwardMergeReadAt(ctx, e.store, tx, e.store.TaskPullRequests, fact.Issue, fact.Read)
	if err != nil {
		return intake.Result{}, err
	}
	if pr == nil {
		e.logOnCommit(ctx, "workflow: a forward-merge answer no longer applies; the read it answers was superseded, answered or left merging",
			"issue", fact.Issue, "pullRequest", fact.Read.Number, "read", fact.Read.ID, "head", fact.Read.Head)
		return intake.Result{}, nil
	}
	read := *pr.ForwardRead
	read.Answer = &fact.Answer
	read.Clean = fact.Answer.Clean()
	pr.ForwardRead = &read
	return intake.Result{}, e.putPullRequest(ctx, tx, *pr)
}

// ForwardMergeReadAt is the executor's read-only fence for a queued forward-merge read. It loads
// each task's pull request as its row alone (record.Store.TaskPullRequestRows), since the executor
// writes nothing of the pull request back, and rejects closed, moved-away, superseded and answered
// observations, including an ABA return to the same head.
func ForwardMergeReadAt(ctx context.Context, store record.Store, tx pgx.Tx, key string, row record.ForwardMergeRead) (*record.PullRequest, error) {
	return forwardMergeReadAt(ctx, store, tx, store.TaskPullRequestRows, key, row)
}

// forwardMergeReadAt is the common fence for ForwardMergeReadAt (read-only, TaskPullRequestRows)
// and Engine.forwardMergeComputed (which writes the pull request back, TaskPullRequests). The read
// names its pull request by repository and number, so a linked pull request of another
// repository that carries the same number is never the row the read is about.
func forwardMergeReadAt(ctx context.Context, store record.Store, tx pgx.Tx,
	rows func(context.Context, pgx.Tx, string) ([]record.PullRequest, error),
	key string, row record.ForwardMergeRead) (*record.PullRequest, error) {
	issue, err := store.Issue(ctx, tx, key)
	if err != nil || issue == nil || issue.Generation != row.Generation {
		return nil, err
	}
	prs, err := rows(ctx, tx, key)
	if err != nil {
		return nil, err
	}
	at := slices.IndexFunc(prs, func(pr record.PullRequest) bool {
		return pr.Number == row.Number && strings.EqualFold(pr.Repo, row.Repo)
	})
	if at < 0 {
		return nil, nil
	}
	pr := &prs[at]
	if pr.State != record.PullRequestOpen || pr.Task != row.Task || pr.Repo != row.Repo || pr.Base != row.BaseBranch ||
		pr.HeadSHA != row.Head || pr.ForwardRead == nil {
		return nil, nil
	}
	if read := pr.ForwardRead; read.ForwardMergeRead != row || read.Answer != nil {
		return nil, nil
	}
	s, err := pullRequestScope(ctx, store, tx, *issue, *pr)
	if err != nil || !record.StandsIn(s.issue, phase.Merging) {
		return nil, err
	}
	if lingers, err := record.TreeLingers(ctx, store, tx, issue.Tree); err != nil || lingers {
		return nil, err
	}
	return pr, nil
}
