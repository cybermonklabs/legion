package workflow

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/classify"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/platform/pg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

type PullRequestKey struct {
	Repo         string
	Number       int
	RecheckClock time.Time
}

func keyOf(pr record.PullRequest) PullRequestKey {
	return PullRequestKey{Repo: pr.Repo, Number: pr.Number}
}

func (e *Engine) basePush(ctx context.Context, tx pgx.Tx, fact intake.BasePush) (intake.Result, error) {
	if e.cfg.BasePushed != nil {
		pg.OnCommit(ctx, func() { e.cfg.BasePushed(fact.Repo, fact.Branch, fact.Before, fact.After) })
	}
	open, err := e.store.OpenPullRequestsOnBase(ctx, tx, fact.Repo, fact.Branch)
	if err != nil {
		return intake.Result{}, err
	}
	appliedAt := e.now()
	var owed []BaseRead
	for _, pr := range open {
		if pr.BaseMoved == fact.After {
			continue
		}
		own, err := e.ownPullRequest(ctx, tx, &pr, fact.Repo)
		if err != nil {
			return intake.Result{}, err
		}
		if own == nil {
			continue
		}
		if err := e.store.SetPullRequestBaseMoved(ctx, tx, own.Repo, own.Number, fact.After, appliedAt); err != nil {
			return intake.Result{}, err
		}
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
