package workflow

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/classify"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
)

type PullRequestKey struct {
	Repo         string
	Number       int
	RecheckClock time.Time
}

func keyOf(pr record.PullRequest) PullRequestKey {
	return PullRequestKey{Repo: pr.Repo, Number: pr.Number}
}

func (e *Engine) basePush(ctx context.Context, tx pgx.Tx, fact intake.BasePush, aliases ...string) (intake.Result, error) {
	if e.cfg.BasePushed != nil {
		pg.OnCommit(ctx, func() { e.cfg.BasePushed(fact.Repo, fact.Branch, fact.Before, fact.After) })
	}
	if partner, ok := e.cfg.RepositoryRenames.Partner(fact.Repo); ok {
		aliases = slices.DeleteFunc(aliases, func(name string) bool { return strings.EqualFold(name, partner.String()) })
		pushed, err := ghrepo.Parse("the pushed repository", fact.Repo)
		if err == nil && e.cfg.SameServingRepo != nil && e.cfg.SameServingRepo(pushed, partner) {
			aliases = append(aliases, partner.String())
		}
	}
	open, err := e.store.OpenPullRequestsOnBase(ctx, tx, fact.Repo, fact.Branch, aliases...)
	if err != nil {
		return intake.Result{}, err
	}
	appliedAt := e.now()
	var owed []BaseRead
	var changedIssues []string
	for _, pr := range open {
		if pr.BaseMoved == fact.After {
			continue
		}
		own, err := e.ownPullRequest(ctx, tx, &pr, pr.Repo)
		if err != nil {
			return intake.Result{}, err
		}
		if own == nil {
			continue
		}
		if err := e.store.SetPullRequestBaseMoved(ctx, tx, own.Repo, own.Number, fact.After, appliedAt); err != nil {
			return intake.Result{}, err
		}
		changedIssues = append(changedIssues, own.Issue)
		if e.cfg.ReadBaseMergeStates == nil {
			continue
		}
		read, issue, err := e.mergeStateOwed(ctx, tx, own, true)
		if err != nil {
			return intake.Result{}, err
		}
		if read {
			owed = append(owed, BaseRead{PullRequestKey: keyOf(*own), Once: classify.MergeStateReadOnce(*issue)})
		}
	}
	if len(changedIssues) > 0 {
		waiting, err := e.store.IssuesWithPassedOrWaitingTasks(ctx, tx, e.cfg.Project, changedIssues)
		if err != nil {
			return intake.Result{}, err
		}
		if len(waiting) > 0 {
			if err := e.enqueueAt(ctx, tx, e.cfg.Project, record.BaseSettlement{Issues: waiting}, appliedAt); err != nil {
				return intake.Result{}, err
			}
		}
	}
	if len(owed) > 0 {
		repo, base := fact.Repo, fact.Branch
		pg.OnCommit(ctx, func() { e.cfg.ReadBaseMergeStates(repo, base, owed) })
	}
	return intake.Result{}, nil
}

type BaseRead struct {
	PullRequestKey
	Once bool
}
