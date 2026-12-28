package workflow

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/experiment"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func (e *Engine) recordChildUnderLiveTree(ctx context.Context, tx pgx.Tx, fact intake.DispatchIssue) (intake.Result, error) {
	if fact.Status != "todo" || fact.Parent == "" {
		return intake.Result{}, nil
	}
	parent, err := e.store.Issue(ctx, tx, fact.Parent)
	if err != nil || parent == nil {
		return intake.Result{}, err
	}
	root, err := e.store.Issue(ctx, tx, parent.Tree)
	if err != nil || root == nil {
		return intake.Result{}, err
	}
	live, err := record.TreeLive(ctx, e.store, tx, *root, e.cfg.Steps)
	if err != nil || !live {
		return intake.Result{}, err
	}
	return intake.Result{}, e.recordChild(ctx, tx, *root, fact)
}

func (e *Engine) recordChild(ctx context.Context, tx pgx.Tx, root record.Issue, fact intake.DispatchIssue) error {
	resolution, err := e.ResolveIssueRepository(fact)
	if err != nil {
		return err
	}
	if resolution.Refusal != "" {
		return e.refuseChild(ctx, tx, root, fact.Key, fact.Parent, fact.ResolvedRepo, resolution)
	}
	if err := e.enterChild(ctx, tx, root, fact, root.TreeRun(), false, resolution); err != nil {
		return err
	}
	runs, err := factRunsOf(ctx)
	if err != nil {
		return err
	}
	runs.parentChanged = true
	e.HearRepository(ctx, resolution.GitHubRepo)
	return experiment.DrawAndRecord(ctx, tx, e.store, fact.Key, e.cfg.Experiments, config.ExperimentIssue, e.cfg.ExperimentSource, e.now(), fact.CreatedAt)
}

func RecordedFact(issue record.Issue) intake.DispatchIssue {
	fact := intake.DispatchIssue{
		Key: issue.Key, Seq: issue.LastDispatchSeq, Status: issue.Status, Title: issue.Title,
		Rank: issue.Rank, Priority: issue.Priority, Resolved: issue.Resolved, HandedOver: issue.HandedOver, ResolvedRepo: issue.Repo,
		TodoMoveSeq: issue.TodoMoveSeq,
	}
	if issue.Parent != nil {
		fact.Parent = *issue.Parent
	}
	return fact
}

func recordedResolution(issue record.Issue) Resolution {
	return Resolution{Repo: issue.Repo, DefaultBranch: issue.DefaultBranch, GitHubRepo: issue.GitHubRepo}
}

func (e *Engine) ReenterChild(ctx context.Context, tx pgx.Tx, child record.Issue, fact intake.DispatchIssue) error {
	root, err := e.store.Issue(ctx, tx, child.Tree)
	if err != nil || root == nil {
		return err
	}
	live, err := record.TreeLive(ctx, e.store, tx, *root, e.cfg.Steps)
	if err != nil || !live {
		return err
	}
	if RunsNextChange(child) {
		return e.keepNextChange(ctx, tx, child, fact)
	}
	if _, proven := fact.ReadmissionSeq(); !proven {
		return nil
	}
	next := child.Generation + 1
	if err := e.RetireOpenLook(ctx, tx, child.Key); err != nil {
		return err
	}
	if err := e.EndOpenRetro(ctx, tx, child, record.RetroEndTodo); err != nil {
		return err
	}
	if err := e.ClearGeneration(ctx, tx, child, e.now()); err != nil {
		return err
	}
	readmitted := fact.Requester != claim.RoleArchitect
	if err := e.enterChild(ctx, tx, *root, fact, next, readmitted, recordedResolution(child)); err != nil {
		return err
	}
	if err := e.CarryOpenRequests(ctx, tx, child.Key, next); err != nil {
		return err
	}
	return e.notice(ctx, tx, child.Key, ChildReenteredNotice(child.Key, root.Key))
}

func (e *Engine) enterChild(ctx context.Context, tx pgx.Tx, root record.Issue, fact intake.DispatchIssue, generation uint64,
	readmitted bool, at Resolution) error {
	parentKey := fact.Parent
	child := record.Issue{Key: fact.Key, Tree: root.Tree, Project: root.Project, Title: fact.Title, Parent: &parentKey, OwnState: record.IssueAdmitted,
		Generation: generation, Status: fact.Status, Rank: fact.Rank, Priority: fact.Priority, Resolved: fact.Resolved, HandedOver: fact.HandedOver, LastDispatchSeq: fact.Seq, DispatchStatus: fact.Status,
		TodoMoveSeq: fact.TodoMove(), Repo: at.Repo, DefaultBranch: at.DefaultBranch, GitHubRepo: at.GitHubRepo}
	if readmitted {
		child.ReadmittedGeneration = generation
		child.ReadmittedSeq, _ = fact.ReadmissionSeq()
	}
	return e.WriteIssue(ctx, tx, child)
}

func (e *Engine) treeMembers(ctx context.Context, tx pgx.Tx, root record.Issue) ([]record.Issue, error) {
	return e.store.TreeIssues(ctx, tx, root.Tree)
}
