package workflow

import (
	"context"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func (e *Engine) readForwardMerge(ctx context.Context, tx pgx.Tx, s TaskScope, pr *record.PullRequest) error {
	reviewing := s.reviewRoundOpen()
	if (!reviewing && !record.StandsIn(s.issue, phase.Merging)) || pr.State != record.PullRequestOpen || pr.HeadSHA == "" {
		return nil
	}
	if lingers, err := record.TreeLingers(ctx, e.store, tx, s.issue.Tree); err != nil || lingers {
		return err
	}
	reviewer, err := e.phaseRowOn(ctx, tx, s.issue, s.walk, claim.RoleReviewer)
	if err != nil {
		return err
	}
	d := reviewer.Decision
	own := true
	if pr.Linked {
		row, err := e.scopePullRequestRow(ctx, tx, s)
		if err != nil {
			return err
		}
		own = e.roundsOwn(row, *pr)
		if !own {
			if !worksLinks(s) || !mergesInRound(*pr, false) {
				return nil
			}
			d = pr.ReviewDecision
		}
	}
	from := ""
	if d != nil && d.State == "approved" && (reviewing || !d.Person ||
		reviewer.Completed() && (!own || reviewer.HandoffCommit == d.Head)) {
		from = d.Head
	}
	if reviewing && (from == "" || from == pr.HeadSHA || pr.Base == "") {
		return nil
	}
	read := record.ForwardMergeRead{ID: uuid.NewString(), Generation: s.issue.Generation, Task: pr.Task,
		Repo: pr.Repo, Number: pr.Number, BaseBranch: pr.Base, From: from, Head: pr.HeadSHA}
	pr.ForwardRead = &record.ForwardRead{ForwardMergeRead: read}
	if err := e.putPullRequest(ctx, tx, *pr); err != nil {
		return err
	}
	return e.enqueue(ctx, tx, s.issue.Key, read)
}

func (e *Engine) clearForwardReads(ctx context.Context, tx pgx.Tx, issue string, clears func(record.PullRequest) bool) error {
	prs, err := e.store.TaskPullRequests(ctx, tx, issue)
	if err != nil {
		return err
	}
	for _, pr := range prs {
		if pr.ForwardRead == nil || (clears != nil && !clears(pr)) {
			continue
		}
		if err := e.dropForwardRead(ctx, tx, &pr); err != nil {
			return err
		}
	}
	return nil
}

func (e *Engine) dropForwardRead(ctx context.Context, tx pgx.Tx, pr *record.PullRequest) error {
	if pr.ForwardRead == nil {
		return nil
	}
	pr.ForwardRead = nil
	return e.putPullRequest(ctx, tx, *pr)
}

func (e *Engine) ReadForward(ctx context.Context, tx pgx.Tx, issue record.Issue, task record.TaskID, from, to string) error {
	own, err := e.store.PullRequestRowOfTask(ctx, tx, task)
	if err != nil || own == nil || own.State != record.PullRequestOpen || own.HeadSHA != to || from == "" || own.Base == "" {
		return err
	}
	if read := own.ForwardRead; read != nil && read.From == from && read.Head == to && read.BaseBranch == own.Base {
		if answerDecided(read.Answer) {
			return nil
		}
		if read.Answer == nil {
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
	pr, scope, err := forwardMergeReadAt(ctx, e.store, tx, e.store.PullRequestByNumber, fact.Issue, fact.Read)
	if err != nil {
		return intake.Result{}, err
	}
	if pr == nil {
		e.logOnCommit(ctx, "workflow: a forward-merge answer no longer applies",
			"issue", fact.Issue, "pullRequest", fact.Read.Number, "read", fact.Read.ID, "head", fact.Read.Head)
		return intake.Result{}, nil
	}
	prior := *pr
	read := *pr.ForwardRead
	read.Answer = &fact.Answer
	read.Clean = fact.Answer.From == read.From && fact.Answer.To == read.Head && fact.Answer.Clean()
	pr.ForwardRead = &read
	if !fact.Read.Carry {
		takeBackPushedDecision(pr)
	}
	if err := e.putPullRequest(ctx, tx, *pr); err != nil || fact.Read.Carry {
		return intake.Result{}, err
	}
	if !scope.reviewRoundOpen() {
		return intake.Result{}, nil
	}
	if lingers, err := record.TreeLingers(ctx, e.store, tx, scope.issue.Tree); err != nil || lingers {
		return intake.Result{}, err
	}
	return intake.Result{}, e.reaskRound(ctx, tx, scope, pr, prior, "the read of the new head")
}

func ForwardMergeReadAt(ctx context.Context, store record.Store, tx pgx.Tx, key string, row record.ForwardMergeRead) (*record.PullRequest, error) {
	pr, _, err := forwardMergeReadAt(ctx, store, tx, store.PullRequestRowByNumber, key, row)
	return pr, err
}

func forwardMergeReadAt(ctx context.Context, store record.Store, tx pgx.Tx,
	lookup func(context.Context, pgx.Tx, string, int) (*record.PullRequest, error),
	key string, row record.ForwardMergeRead) (*record.PullRequest, TaskScope, error) {
	issue, err := store.Issue(ctx, tx, key)
	if err != nil || issue == nil || issue.Generation != row.Generation {
		return nil, TaskScope{}, err
	}
	pr, err := lookup(ctx, tx, row.Repo, row.Number)
	if err != nil || pr == nil {
		return nil, TaskScope{}, err
	}
	if pr.State != record.PullRequestOpen || pr.Issue != key || pr.Repo != row.Repo || pr.Task != row.Task ||
		pr.Base != row.BaseBranch || pr.HeadSHA != row.Head || pr.ForwardRead == nil {
		return nil, TaskScope{}, nil
	}
	if read := pr.ForwardRead; read.ForwardMergeRead != row || read.Answer != nil {
		return nil, TaskScope{}, nil
	}
	s, err := pullRequestScope(ctx, store, tx, *issue, *pr)
	if err != nil {
		return nil, TaskScope{}, err
	}
	if row.Carry {
		if lingers, err := record.TreeLingers(ctx, store, tx, issue.Tree); err != nil || lingers {
			return nil, TaskScope{}, err
		}
	}
	return pr, s, nil
}
