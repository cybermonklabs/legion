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

// ReadForward queues the read a pass of task waits for (the workflow core's read_forward): of the
// task's own open pull request at head to, whether only merges of main lead from from to it
// (record.ForwardMergeRead.Carry), unless the pull request already holds an observation of that
// pair whose answer Dispatch read and decided (dispatch.ForwardMergeAnswer.Carries), or a Carry
// read still pending whose outbox row has not finished (record.Store.ForwardMergeReadQueued). The
// core asks it at each settle until a decided answer names the pair. A Carry read whose row
// finished with no answer, as when the fence dropped it while the pull request was closed, a
// pending merging observation (which the fence drops once the issue leaves merging, queued or
// not), and one Dispatch could not read or whose answer decides nothing, are asked again as a
// Carry read.
func (e *Engine) ReadForward(ctx context.Context, tx pgx.Tx, issue record.Issue, task record.TaskID, from, to string) error {
	own, err := e.store.PullRequestRowOfTask(ctx, tx, task)
	if err != nil || own == nil || own.State != record.PullRequestOpen || own.HeadSHA != to || from == "" || own.Base == "" {
		return err
	}
	if read := own.ForwardRead; read != nil && read.From == from && read.MatchesPullRequest(*own, issue.Generation) {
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
	next := record.ForwardRead{ForwardMergeRead: read}
	if prev := pr.ForwardRead; prev != nil && prev.MatchesPullRequest(pr, issue.Generation) {
		next.History = prev.History
		if prev.From != "" && prev.From != from && prev.Answer != nil {
			if carries, decided := prev.Answer.Carries(); decided {
				if next.History == nil {
					next.History = make(map[string]bool)
				}
				next.History[prev.From] = carries
			}
		}
	}
	pr.ForwardRead = &next
	if err := e.putPullRequest(ctx, tx, pr); err != nil {
		return err
	}
	return e.enqueue(ctx, tx, issue.Key, read)
}

// answerDecided says whether a forward-merge answer is held and decides whether only merges of
// main lead between its pair (dispatch.ForwardMergeAnswer.Carries).
func answerDecided(answer *dispatch.ForwardMergeAnswer) bool {
	if answer == nil {
		return false
	}
	_, decided := answer.Carries()
	return decided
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
// observations, including an ABA return to the same head, and, but for a Carry read, observations
// of an issue that no longer stands in merging.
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
