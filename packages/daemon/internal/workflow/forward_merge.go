package workflow

import (
	"context"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/classify"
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

// ReadForward asks Dispatch whether to, the head of task's open pull request, adds only merges of its
// base to from, unless a read of that pair on that base already decided or is queued. approval marks
// the read as the review app's approval's (record.ApprovalReadPrefix): an answered approval read ends
// the approval's wait whatever it decided, so it is never asked again, while an attestation's read is
// asked again until Dispatch decides.
func (e *Engine) ReadForward(ctx context.Context, tx pgx.Tx, issue record.Issue, task record.TaskID, from, to string, approval bool) error {
	own, err := e.store.PullRequestRowOfTask(ctx, tx, task)
	if err != nil || own == nil || own.State != record.PullRequestOpen || own.HeadSHA != to || from == "" || own.Base == "" {
		return err
	}
	if read := own.ForwardRead; read != nil && read.From == from && read.Head == to && read.BaseBranch == own.Base {
		if answerDecided(read.Answer) || approval && read.Answer != nil {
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
	id := uuid.NewString()
	if approval {
		id = record.ApprovalReadPrefix + id
	}
	read := record.ForwardMergeRead{ID: id, Generation: issue.Generation, Task: pr.Task, Repo: pr.Repo,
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
	prior := *pr
	read := *pr.ForwardRead
	read.Answer = &fact.Answer
	read.Clean = fact.Answer.Clean()
	pr.ForwardRead = &read
	if err := e.putPullRequest(ctx, tx, *pr); err != nil {
		return intake.Result{}, err
	}
	if !fact.Read.ForApproval() {
		return intake.Result{}, nil
	}
	if _, decided := fact.Answer.Carries(); !decided {
		e.logOnCommit(ctx, "workflow: Dispatch's forward-merge answer decides nothing, so the review app's approval of the read's from commit stays set aside at its head",
			"issue", fact.Issue, "pullRequest", fact.Read.Number, "read", fact.Read.ID, "from", fact.Read.From, "head", fact.Read.Head,
			"answerRead", fact.Answer.Read, "reason", fact.Answer.Reason)
	}
	return intake.Result{}, e.settleForwardRound(ctx, tx, fact.Issue, prior)
}

// settleForwardRound settles the review round that pullRound held for this answer: the review app's
// approval of a commit other than prior's head, whose own read was pending before the answer
// (classify.ForwardPending on prior). The approval now counts at the head, or the round is told stuck.
// The round before the answer is read with prior, as reaskRound reads it, so a linked pull request
// that keeps the round stuck tells the owner nothing again.
func (e *Engine) settleForwardRound(ctx context.Context, tx pgx.Tx, key string, prior record.PullRequest) error {
	issue, err := e.store.Issue(ctx, tx, key)
	if err != nil || issue == nil {
		return err
	}
	s, err := pullRequestScope(ctx, e.store, tx, *issue, prior)
	if err != nil || s.roundAt() != phase.Reviewing {
		return err
	}
	reviewer, err := e.phaseRowOn(ctx, tx, s.issue, s.walk, claim.RoleReviewer)
	if err != nil {
		return err
	}
	d := reviewer.Decision
	if d == nil || d.State != "approved" || d.Person || !classify.ForwardPending(prior, d.Head) {
		return nil
	}
	own, err := e.scopePullRequestRow(ctx, tx, s)
	if err != nil || own == nil || !e.samePullRequest(*own, prior) {
		return err
	}
	pulls, err := e.roundPullsOn(ctx, tx, s, own)
	if err != nil {
		return err
	}
	before := e.reviewRound(s.roundAt(), reviewer, e.withPull(pulls, prior))
	_, err = e.settleRound(ctx, tx, s, reviewer, pulls, before, byForward)
	return err
}

// readApprovalForward asks Dispatch whether own's head adds only merges of its base to reviewed, the
// commit the review app approved, with a read marked as the approval's (record.ApprovalReadPrefix). It
// keeps the approval's read of that pair while the outbox holds it. It gives own's pull request with
// that read pending, or nil where it asks nothing. The answer comes back as
// intake.ForwardMergeComputed, which settles the round again (settleForwardRound).
func (e *Engine) readApprovalForward(ctx context.Context, tx pgx.Tx, s TaskScope, reviewed string, own record.PullRequest) (*record.PullRequest, error) {
	if classify.ForwardPending(own, reviewed) {
		queued, err := e.store.ForwardMergeReadQueued(ctx, tx, s.issue.Key, own.ForwardRead.ID)
		if err != nil {
			return nil, err
		}
		if queued {
			return &own, nil
		}
	}
	prs, err := e.store.TaskPullRequests(ctx, tx, s.issue.Key)
	if err != nil {
		return nil, err
	}
	at := slices.IndexFunc(prs, func(pr record.PullRequest) bool { return e.samePullRequest(pr, own) })
	if at < 0 {
		return nil, nil
	}
	pr := prs[at]
	if pr.State != record.PullRequestOpen || pr.HeadSHA != own.HeadSHA || pr.Base != own.Base || pr.Base == "" || pr.Task == "" {
		return nil, nil
	}
	read := record.ForwardMergeRead{ID: record.ApprovalReadPrefix + uuid.NewString(), Generation: s.issue.Generation, Task: pr.Task,
		Repo: pr.Repo, Number: pr.Number, BaseBranch: pr.Base, From: reviewed, Head: pr.HeadSHA, Carry: true}
	pr.ForwardRead = &record.ForwardRead{ForwardMergeRead: read}
	if err := e.putPullRequest(ctx, tx, pr); err != nil {
		return nil, err
	}
	if err := e.enqueue(ctx, tx, s.issue.Key, read); err != nil {
		return nil, err
	}
	return &pr, nil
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
