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

// RecordedFact is the todo fact an issue's own record already says, for a run no live event
// brought: admission's promotion of a stranded child (ReenterChild) and Adopt's entry of a queued
// root's todo members. It is a fact the daemon builds from its own record, so it keeps the stored
// priority by copying it: a fact built from what Dispatch sent carries Dispatch's, null included,
// and replaces it.
func RecordedFact(issue record.Issue) intake.DispatchIssue {
	fact := intake.DispatchIssue{
		Key: issue.Key, Seq: issue.LastDispatchSeq, Status: issue.Status, Title: issue.Title,
		Rank: issue.Rank, Priority: issue.Priority, Resolved: issue.Resolved, HandedOver: issue.HandedOver, ResolvedRepo: issue.Repo,
	}
	if issue.Parent != nil {
		fact.Parent = *issue.Parent
	}
	return fact
}

func recordedResolution(issue record.Issue) Resolution {
	return Resolution{Repo: issue.Repo, DefaultBranch: issue.DefaultBranch, GitHubRepo: issue.GitHubRepo}
}

// ReenterChild takes a recorded child set back to todo into a new run under its live tree, the way
// recordChildUnderLiveTree enters an unrecorded one: the run is the child's next generation, so no
// row its previous run queued acts on it; the previous run's facts are cleared, and the architect
// above the child is told. A child whose tree is not live is an orphan, which admission, running
// after this handler, admits as a root of its own. fact carries the values the new generation
// takes — a live todo event's for a reopened child, or the child's own already-recorded ones for
// admission's promotion of a stranded child no live event ever reopened, so the run is exported
// for that caller too: one re-entry, not two.
//
// A todo on a child whose next change runs in that live tree (runsNextChange) asks for the work
// that change is doing already: the change carries the request that opened it, so a later todo on
// it only reasserts its status. So such a child is not re-entered: a new generation would no longer
// be that change, and its request would move to a run that is no change (keepNextChange). A child
// of a tree that is not live is left to admission's orphan door, a held child is re-entered, and
// admission re-enters only stranded children at done, whose change no longer runs.
//
// A done child's open production check stays open, at its look, through the new run, as a
// re-admitted root's does: no look starts while the run holds the child (endLookPending,
// checkWakeDue), and the check closes by its own report, at its bound (checkBound), when the run's
// merge stands the child in verifying, as replaced by that merge (closeEarlierCheck), or when the
// run leaves the workflow with no merge (leave). Only the task of its look ends here (RetireOpenLook), so the new run's worker on
// the checking role's claim is never sent it. Its open retro after the close ends as stopped by the
// todo, with no rating (EndOpenRetro), and the ended retro refuses the retro's report. The run's
// generation fences a completion left by an interrupted phase, and the look id keeps a completion
// of the old run from counting as a report on the check, as the close at the re-entry did before:
// only a report that gives the id of the check's current look, which that look's own task alone
// gave, is one (dispatch://INFRA-3518). So every claim stays live, and a report of the look its
// role read still counts while the child runs.
//
// A re-entry is a todo's rerun as today, the path a request takes on a child whose work never
// merged, so the new run carries each open request of the child, whatever earlier run carried it
// (CarryOpenRequests): the run's merge ends them, and the judge of its close starts no change for
// them.
func (e *Engine) ReenterChild(ctx context.Context, tx pgx.Tx, child record.Issue, fact intake.DispatchIssue) error {
	root, err := e.store.Issue(ctx, tx, child.Tree)
	if err != nil || root == nil {
		return err
	}
	live, err := record.TreeLive(ctx, e.store, tx, *root, e.cfg.Steps)
	if err != nil || !live {
		return err
	}
	if runsNextChange(child) {
		return e.keepNextChange(ctx, tx, child, fact)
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
		Repo: at.Repo, DefaultBranch: at.DefaultBranch, GitHubRepo: at.GitHubRepo}
	if readmitted {
		child.ReadmittedGeneration, child.ReadmittedSeq = generation, fact.Seq
	}
	return e.WriteIssue(ctx, tx, child)
}

func (e *Engine) treeMembers(ctx context.Context, tx pgx.Tx, root record.Issue) ([]record.Issue, error) {
	return e.store.TreeIssues(ctx, tx, root.Tree)
}
