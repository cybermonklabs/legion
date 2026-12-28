package daemon

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func (w *workflowRuntime) readRetainedMergedPullRequest(ctx context.Context, issue record.Issue, task record.PlanTask, run record.Run,
	receipt record.RetainedReviewReceipt, payload record.PullRequestBranchRead,
) error {
	var generation *record.RunRetro
	if err := store.TransactWith(ctx, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		generation, err = w.records.RunRetro(ctx, tx, issue.Key, issue.Generation)
		return err
	}); err != nil {
		return err
	}
	if generation == nil || generation.StartedAt.IsZero() {
		return nil
	}
	notBefore := generation.StartedAt.Truncate(time.Second)
	branch := task.BranchOf(issue.Key)
	read, cancel := context.WithTimeout(githubrate.WithCaller(ctx, callerPullRequestReads), issueRead)
	defer cancel()
	recorded, err := ghrepo.Parse("the issue's repository", issue.GitHubRepo)
	if err != nil {
		return err
	}
	github, served, err := w.servedClient(read, recorded)
	if err != nil {
		return err
	}
	listed, err := github.PullRequestCandidatesOn(read, served.Owner(), branch, "closed")
	if err != nil {
		return fmt.Errorf("list the closed pull requests of %s on %s: %w", served, branch, err)
	}
	repo := w.heardSpelling(issue.GitHubRepo)
	slices.SortFunc(listed, func(a, b githubrest.PullRequest) int { return cmp.Compare(a.Number, b.Number) })
	for _, candidate := range listed {
		if candidate.Number <= 0 || candidate.State != "closed" || candidate.CreatedAt.IsZero() ||
			candidate.Head.Ref != branch || candidate.Head.SHA != receipt.InputHead || candidate.Base.Ref != receipt.BaseRef ||
			!candidate.HeadInBase() || !strings.EqualFold(candidate.BaseRepository(), served.String()) {
			continue
		}
		_, pull, err := w.readPullRequest(read, record.PullRequest{Repo: repo, Number: candidate.Number})
		if err != nil {
			return fmt.Errorf("read candidate retained pull %s#%d: %w", repo, candidate.Number, err)
		}
		if !pull.Merged || pull.State != "closed" || pull.Number != candidate.Number ||
			pull.Head.Ref != branch || pull.Head.SHA != receipt.InputHead || pull.Base.Ref != receipt.BaseRef ||
			!strings.EqualFold(pull.baseRepository(), served.String()) {
			continue
		}
		if pull.MergedAt.IsZero() || !commitid.Valid(pull.MergeCommitSHA) {
			return fmt.Errorf("GitHub reports retained pull %s#%d merged with no dated merge commit", repo, pull.Number)
		}
		if pull.MergedAt.Before(notBefore) || pull.MergedAt.Before(candidate.CreatedAt) {
			continue
		}
		opened := intake.OpenedOn(repo, branch, candidate)
		opened.UpdatedAt = candidate.CreatedAt
		guard := retainedMergedOpenGuard{w: w, issue: issue, task: task, run: run, receipt: receipt, payload: payload}
		handlers := append([]intake.Handler{guard}, w.handlers...)
		eventID := fmt.Sprintf("retained-merged-open:%s:%s:%s#%d", w.dispatchProject, receipt.ComparisonID, repo, pull.Number)
		if _, err := intake.ApplyFact(ctx, w.pool, "github", eventID, opened, handlers...); err != nil {
			if errors.Is(err, errRetainedMergedOpenStale) {
				return nil
			}
			return fmt.Errorf("apply the recovered open of retained pull %s#%d: %w", repo, pull.Number, err)
		}
		pr, err := w.pullRequestRow(ctx, pullReadOf(repo, pull.Number))
		if err != nil || pr == nil || pr.Issue != issue.Key || pr.Task != task.Task || pr.Branch != branch ||
			pr.HeadSHA != pull.Head.SHA || pr.State == record.PullRequestMerged {
			return err
		}
		_, err = w.recordReadEnd(ctx, *pr, pull, time.Now().UTC())
		return err
	}
	return nil
}

var errRetainedMergedOpenStale = errors.New("the retained review moved before its externally merged pull could be recorded")

type retainedMergedOpenGuard struct {
	w       *workflowRuntime
	issue   record.Issue
	task    record.PlanTask
	run     record.Run
	receipt record.RetainedReviewReceipt
	payload record.PullRequestBranchRead
}

func (g retainedMergedOpenGuard) Apply(ctx context.Context, tx pgx.Tx, fact intake.Fact) (intake.Result, error) {
	if _, opened := fact.(intake.PullRequestOpened); !opened {
		return intake.Result{}, nil
	}
	fresh, err := g.w.retainedReviewPullTarget(ctx, tx, g.issue.Key, g.payload)
	if err != nil {
		return intake.Result{}, err
	}
	if fresh == nil || fresh.issue.Generation != g.issue.Generation || fresh.issue.GitHubRepo != g.issue.GitHubRepo ||
		fresh.task.BranchOf(g.issue.Key) != g.task.BranchOf(g.issue.Key) || fresh.task.JoinAttempt != g.task.JoinAttempt ||
		fresh.run.Ref != g.run.Ref || fresh.run.Entry.Entry != g.run.Entry.Entry || fresh.receipt != g.receipt {
		return intake.Result{}, errRetainedMergedOpenStale
	}
	return intake.Result{}, nil
}
