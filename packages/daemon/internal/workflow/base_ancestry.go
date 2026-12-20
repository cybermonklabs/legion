package workflow

import (
	"context"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func (e *Engine) passedHeadOnBase(ctx context.Context, tx pgx.Tx, fact intake.PassedHeadOnBase) (intake.Result, error) {
	issue, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil || issue == nil || issue.Generation != fact.Generation || !e.sameRepository(issue.Repo, fact.Repo) {
		return intake.Result{}, err
	}
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil || stored == nil {
		return intake.Result{}, err
	}
	if _, ok := stored.TaskOf(fact.Task); !ok {
		return intake.Result{}, nil
	}
	base, err := stored.BaseOf(*issue, fact.Task)
	if err != nil || base != fact.Base {
		return intake.Result{}, err
	}
	wrote, err := e.store.SetPassedHeadOnBase(ctx, tx, issue.Key, issue.Generation, fact.Task, fact.Head)
	if err != nil || !wrote {
		return intake.Result{}, err
	}
	s, _ := scopeOn(*issue, stored, fact.Task)
	_, err = e.putScope(ctx, tx, &s)
	return intake.Result{}, err
}

func (e *Engine) queueBaseAncestryOnPush(ctx context.Context, tx pgx.Tx, fact intake.BasePush) error {
	repos := []string{strings.ToLower(fact.Repo)}
	if partner, ok := e.cfg.RepositoryRenames.Partner(fact.Repo); ok {
		repos = append(repos, strings.ToLower(partner.String()))
	}
	keys, err := e.store.IssuesWithUnreadBaseHeads(ctx, tx, e.cfg.Project, repos, fact.Branch)
	if err != nil {
		return err
	}
	for _, key := range keys {
		issue, err := e.store.Issue(ctx, tx, key)
		if err != nil {
			return err
		}
		if issue == nil || !record.InWorkflow(*issue) {
			continue
		}
		stored, err := e.store.Plan(ctx, tx, key, issue.Generation)
		if err != nil {
			return err
		}
		if stored == nil {
			continue
		}
		for _, task := range stored.Tasks {
			if task.PassedHead == "" || task.PassedHeadOnBase == task.PassedHead {
				continue
			}
			base, err := stored.BaseOf(*issue, task.Task)
			if err != nil {
				return err
			}
			if base == fact.Branch {
				if err := record.EnqueueBaseAncestryRead(ctx, tx, e.store, key, issue.Generation, e.now()); err != nil {
					return err
				}
				break
			}
		}
	}
	return nil
}

func (e *Engine) planBaseAncestryChanged(ctx context.Context, tx pgx.Tx, issue record.Issue, before *record.StoredPlan) error {
	after, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil || after == nil {
		return err
	}
	for _, task := range before.Tasks {
		if task.PassedHead == "" {
			continue
		}
		if _, ok := after.TaskOf(task.Task); !ok {
			continue
		}
		oldBase, err := before.BaseOf(issue, task.Task)
		if err != nil {
			return err
		}
		newBase, err := after.BaseOf(issue, task.Task)
		if err != nil {
			return err
		}
		if oldBase == newBase {
			continue
		}
		if err := e.store.ClearTaskBaseAncestry(ctx, tx, issue.Key, issue.Generation, task.Task); err != nil {
			return err
		}
		if err := record.EnqueueBaseAncestryRead(ctx, tx, e.store, issue.Key, issue.Generation, e.now()); err != nil {
			return err
		}
	}
	return nil
}

func (e *Engine) repositoryBaseAncestryChanged(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return err
	}
	if err := e.store.ClearIssueBaseAncestry(ctx, tx, issue.Key); err != nil {
		return err
	}
	if stored != nil {
		for _, task := range stored.Tasks {
			if task.PassedHead != "" {
				return record.EnqueueBaseAncestryRead(ctx, tx, e.store, issue.Key, issue.Generation, e.now())
			}
		}
	}
	return nil
}
