package workflow

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/classify"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// PullRequestKey names one pull request by its repository, as the record's row spells it, and its
// number: GitHub's own name of a pull request and the record's key (record.PullRequest.Repo and
// Number), as the engine asks the daemon to read one (Config.ReadMergeState, ReadBaseMergeStates).
// An issue can hold several pull requests, on one task's branch and in other repositories, so
// neither the issue nor its task says which pull request a read is of (dispatch://INFRA-5910
// decision 16).
type PullRequestKey struct {
	Repo   string
	Number int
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
		if err := e.store.SetPullRequestBaseMoved(ctx, tx, own.Repo, own.Number, fact.After); err != nil {
			return intake.Result{}, err
		}
		if e.cfg.ReadBaseMergeStates == nil {
			continue
		}
		read, issue, err := e.mergeStateOwed(ctx, tx, own, causeMove)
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

// BaseRead identifies a pull request by its repository and number for a read of its merge state
// in its base's batch (Config.ReadBaseMergeStates). Once asks for a single read rather than a
// ladder of reads (classify.MergeStateReadOnce). GitHub answers unknown for a head in the merge
// queue, and that answer needs no follow-up when Once is set.
type BaseRead struct {
	PullRequestKey
	Once bool
}
