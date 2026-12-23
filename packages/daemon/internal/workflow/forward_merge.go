package workflow

import (
	"context"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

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

func (e *Engine) ReadForward(ctx context.Context, tx pgx.Tx, issue record.Issue, task record.TaskID, from, to string) error {
	own, err := e.store.PullRequestRowOfTask(ctx, tx, task)
	if err != nil || own == nil || own.State != record.PullRequestOpen || own.HeadSHA != to || from == "" || own.Base == "" {
		return err
	}
	if read := own.ForwardRead; read != nil && read.From == from && read.Head == to {
		if answerDecided(read.Answer) {
			return nil
		}
		if read.Carry && read.Answer == nil {
			queued, err := e.store.ForwardMergeReadQueued(ctx, tx, issue.Key, read.ID)
			if err != nil || queued {
				return err
			}
		}
	}
	prs, err := e.store.TaskPullRequests(ctx, tx, issue.Key)
	if err != nil {
		return err
	}
	at := slices.IndexFunc(prs, func(pr record.PullRequest) bool { return pr.Repo == own.Repo && pr.Number == own.Number })
	if at < 0 {
		return nil
	}
	pr := prs[at]
	read := record.ForwardMergeRead{ID: uuid.NewString(), Generation: issue.Generation, Task: pr.Task, Repo: pr.Repo,
		Number: pr.Number, BaseBranch: pr.Base, From: from, Head: to, Carry: true}
	pr.ForwardRead = &record.ForwardRead{ForwardMergeRead: read}
	if err := e.putPullRequest(ctx, tx, pr); err != nil {
		return err
	}
	return e.enqueue(ctx, tx, issue.Key, read)
}

func answerDecided(answer *dispatch.ForwardMergeAnswer) bool {
	if answer == nil {
		return false
	}
	_, decided := answer.Carries()
	return decided
}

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

func ForwardMergeReadAt(ctx context.Context, store record.Store, tx pgx.Tx, key string, row record.ForwardMergeRead) (*record.PullRequest, error) {
	return forwardMergeReadAt(ctx, store, tx, store.TaskPullRequestRows, key, row)
}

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
		return pr.Number == row.Number && pr.Repo == row.Repo
	})
	if at < 0 {
		return nil, nil
	}
	pr := &prs[at]
	if pr.State != record.PullRequestOpen || pr.Task != row.Task || pr.Base != row.BaseBranch ||
		pr.HeadSHA != row.Head || pr.ForwardRead == nil {
		return nil, nil
	}
	if read := pr.ForwardRead; read.ForwardMergeRead != row || read.Answer != nil {
		return nil, nil
	}
	s, err := pullRequestScope(ctx, store, tx, *issue, *pr)
	if err != nil || !row.Carry && !record.StandsIn(s.issue, phase.Merging) {
		return nil, err
	}
	if lingers, err := record.TreeLingers(ctx, store, tx, issue.Tree); err != nil || lingers {
		return nil, err
	}
	return pr, nil
}
