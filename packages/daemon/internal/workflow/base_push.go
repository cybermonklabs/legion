package workflow

import (
	"cmp"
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
	if fact.Branch == "" {
		return intake.Result{}, nil
	}
	if partner, ok := e.cfg.RepositoryRenames.Partner(fact.Repo); ok {
		aliases = slices.DeleteFunc(aliases, func(name string) bool { return strings.EqualFold(name, partner.String()) })
		pushed, err := ghrepo.Parse("the pushed repository", fact.Repo)
		if err == nil && e.cfg.SameServingRepo != nil && e.cfg.SameServingRepo(pushed, partner) {
			aliases = append(aliases, partner.String())
		}
	}
	names := append([]string{fact.Repo}, aliases...)
	partners := make(map[string]string, len(names))
	for at, name := range names {
		names[at] = strings.ToLower(name)
		if partner, ok := e.cfg.RepositoryRenames.Partner(name); ok {
			partners[names[at]] = strings.ToLower(partner.String())
		}
	}
	appliedAt := e.now()
	moved, err := e.store.MoveOpenPullRequestBases(ctx, tx, e.cfg.Project, fact.Branch, fact.After, appliedAt, names, partners)
	if err != nil || len(moved) == 0 {
		return intake.Result{}, err
	}
	changedIssues := make([]string, 0, len(moved))
	for _, pr := range moved {
		changedIssues = append(changedIssues, pr.Issue)
	}
	if _, err := e.store.EnqueueBaseSettlements(ctx, tx, e.cfg.Project, changedIssues, appliedAt); err != nil {
		return intake.Result{}, err
	}
	if e.cfg.ReadBaseMergeStates != nil {
		if err := e.enqueueAt(ctx, tx, e.cfg.Project, record.BaseRecheck{Repo: fact.Repo, Branch: fact.Branch, Moved: moved}, appliedAt); err != nil {
			return intake.Result{}, err
		}
	}
	return intake.Result{}, nil
}

func (e *Engine) DiscoverBaseRechecks(ctx context.Context, tx pgx.Tx, work record.BaseRecheck) error {
	slices.SortFunc(work.Moved, func(a, b record.MovedPullRequestBase) int {
		return cmp.Or(cmp.Compare(a.Issue, b.Issue), cmp.Compare(a.Branch, b.Branch), cmp.Compare(a.Number, b.Number))
	})
	var owed []BaseRead
	for _, row := range work.Moved {
		pr, err := e.store.PullRequestByNumber(ctx, tx, row.Repo, row.Number)
		if err != nil {
			return err
		}
		if pr == nil || pr.Base != work.Branch {
			continue
		}
		read, issue, err := e.mergeStateOwed(ctx, tx, pr, true)
		if err != nil {
			return err
		}
		if read {
			owed = append(owed, BaseRead{PullRequestKey: keyOf(*pr), Once: classify.MergeStateReadOnce(*issue)})
		}
	}
	if len(owed) > 0 {
		pg.OnCommit(ctx, func() { e.cfg.ReadBaseMergeStates(work.Repo, work.Branch, owed) })
	}
	return nil
}

type BaseRead struct {
	PullRequestKey
	Once bool
}
