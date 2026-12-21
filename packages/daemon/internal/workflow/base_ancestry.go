package workflow

import (
	"context"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/commitid"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// passedHeadOnBase records the outbox's answer of a task's base ancestry (intake.PassedHeadOnBase)
// where it is still an answer of the task's base: the issue at the read's generation and
// repository, the task in its plan, and the branch the read took for its base still the task's base
// (record.ReadTaskBase: its own pull request's recorded base, else the plan's), so an answer read
// before a retarget or a new base in a plan is recorded nowhere. A later pass, or an event that
// moved the task's epoch on since the read began, leaves it unrecorded in the write itself
// (record.Store.RecordBaseAncestry). An answer that changes whether the task's work is on main
// judges the task's scope again; one that only moves the commit a held answer is of does not.
func (e *Engine) passedHeadOnBase(ctx context.Context, tx pgx.Tx, fact intake.PassedHeadOnBase) (intake.Result, error) {
	issue, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil || issue == nil || issue.Generation != fact.Generation || !e.sameRepository(issue.Repo, fact.Repo) {
		return intake.Result{}, err
	}
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil || stored == nil {
		return intake.Result{}, err
	}
	task, ok := stored.TaskOf(fact.Task)
	if !ok {
		return intake.Result{}, nil
	}
	base, err := record.ReadTaskBase(ctx, tx, e.store, *issue, stored, task)
	if err != nil || base != fact.Base {
		return intake.Result{}, err
	}
	held := task.HeldOnBase(issue.Repo, base)
	wrote, err := e.store.RecordBaseAncestry(ctx, tx, issue.Key, issue.Generation, fact.Task, record.BaseAncestry{
		Head: fact.Head, Repo: issue.Repo, Branch: base, Tip: fact.Tip, Epoch: fact.Epoch, Held: fact.Held})
	if err != nil || !wrote || held == fact.Held {
		return intake.Result{}, err
	}
	s, _ := scopeOn(*issue, stored, fact.Task)
	_, err = e.putScope(ctx, tx, &s)
	return intake.Result{}, err
}

// baseAncestryOnPush takes back what a push of fact.Branch can change of the base ancestry answers
// it may bear on. For each task of an issue in the workflow with a passed head whose base is that
// branch (record.ReadTaskBase), or whose answer is of it, the push moves the task's epoch on, so a
// read begun before it records nothing (record.Store.SupersedeBaseAncestry), and a read of the
// issue's bases is queued. A push that can have taken the head off the branch clears an answer of
// the branch at once (record.Store.ClearTaskBaseAncestry): a deletion, since GitHub has no such
// branch to hold the head, and a push GitHub says it forced (intake.BasePush.Forced), a rewrite.
// Any other push keeps the answer: a fast-forward keeps every commit the branch held, and the read
// it queues finds the head gone where it was a rewrite after all. Every push of a listener that
// sends no forced flag is such a push, so its rewrite stands as on main until that read answers. An
// issue out of the workflow is passed over, since nothing reads its answers while it is out (and a
// push of a base of every issue that ever passed a head would read each such issue's plan): its
// return to the workflow moves its epochs on and reads its bases again (record's readBasesAgain).
func (e *Engine) baseAncestryOnPush(ctx context.Context, tx pgx.Tx, fact intake.BasePush) error {
	repos := []string{strings.ToLower(fact.Repo)}
	if partner, ok := e.cfg.RepositoryRenames.Partner(fact.Repo); ok {
		repos = append(repos, strings.ToLower(partner.String()))
	}
	keys, err := e.store.IssuesWithBaseHeadsOn(ctx, tx, e.cfg.Project, repos, fact.Branch)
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
		read := false
		for _, task := range stored.Tasks {
			if task.PassedHead == "" {
				continue
			}
			bound := task.PassedHeadOnBase != "" && task.PassedHeadOnBaseBranch == fact.Branch
			if !bound {
				base, err := record.ReadTaskBase(ctx, tx, e.store, *issue, stored, task)
				if err != nil {
					return err
				}
				if base != fact.Branch {
					continue
				}
			}
			if bound && (commitid.Zero(fact.After) || fact.Forced) {
				err = e.store.ClearTaskBaseAncestry(ctx, tx, key, issue.Generation, task.Task)
			} else {
				err = e.store.SupersedeBaseAncestry(ctx, tx, key, issue.Generation, task.Task)
			}
			if err != nil {
				return err
			}
			read = true
		}
		if read {
			if err := record.EnqueueBaseAncestryRead(ctx, tx, e.store, key, issue.Generation, e.now()); err != nil {
				return err
			}
		}
	}
	return nil
}

// pullRequestBaseChanged takes back the base ancestry answer of the task pr is on the branch of,
// once pr is written with a base the record did not hold of it: a retarget, which GitHub makes with
// no new head, or the first base the record holds. An answer of another branch than the task's base
// now (record.ReadTaskBase) counts no longer, so it is cleared, and the task's base is read again.
func (e *Engine) pullRequestBaseChanged(ctx context.Context, tx pgx.Tx, pr record.PullRequest) error {
	issue, err := e.store.Issue(ctx, tx, pr.Issue)
	if err != nil || issue == nil {
		return err
	}
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil || stored == nil {
		return err
	}
	id, ok := stored.TaskOfBranch(*issue, pr.Repo, pr.Branch)
	if !ok {
		return nil
	}
	task, _ := stored.TaskOf(id)
	if task.PassedHead == "" {
		return nil
	}
	base, err := record.ReadTaskBase(ctx, tx, e.store, *issue, stored, task)
	if err != nil || task.HeldOnBase(issue.Repo, base) {
		return err
	}
	if task.PassedHeadOnBase != "" {
		if err := e.store.ClearTaskBaseAncestry(ctx, tx, issue.Key, issue.Generation, id); err != nil {
			return err
		}
	}
	return record.EnqueueBaseAncestryRead(ctx, tx, e.store, issue.Key, issue.Generation, e.now())
}

// planBaseAncestryChanged clears the answer of each task with a passed head whose base a new plan
// version moved (record.StoredPlan.TaskBase before and after it, with the task's own pull request,
// whose recorded base no plan moves), and queues a read of the new bases.
func (e *Engine) planBaseAncestryChanged(ctx context.Context, tx pgx.Tx, issue record.Issue, before *record.StoredPlan) error {
	after, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil || after == nil {
		return err
	}
	for _, task := range before.Tasks {
		if task.PassedHead == "" {
			continue
		}
		now, ok := after.TaskOf(task.Task)
		if !ok {
			continue
		}
		own, err := e.store.PullRequestRowOfTask(ctx, tx, now.ID)
		if err != nil {
			return err
		}
		oldBase, err := before.TaskBase(issue, task.Task, own)
		if err != nil {
			return err
		}
		newBase, err := after.TaskBase(issue, task.Task, own)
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

// repositoryBaseAncestryChanged clears every answer of the issue's tasks once its repository
// changed, since each is bound to the repository it was read in, and queues a read of the new one.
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
