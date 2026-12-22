package workflow

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/experiment"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// Admission handles a labelled child only if this live-tree path did not record it.
func (e *Engine) recordChildUnderLiveTree(ctx context.Context, tx pgx.Tx, fact intake.DispatchIssue) (intake.Result, error) {
	if !fact.ChildTodo() {
		return intake.Result{}, nil
	}
	if fact.UnprovenChildTodo() {
		return intake.Result{}, e.TellUnprovenChildTodo(ctx, tx, fact)
	}
	parent, err := e.store.Issue(ctx, tx, fact.Parent)
	if err != nil || parent == nil {
		return intake.Result{}, err
	}
	root, err := e.liveRoot(ctx, tx, parent.Tree)
	if err != nil || root == nil {
		return intake.Result{}, err
	}
	return intake.Result{}, e.recordChild(ctx, tx, *root, fact)
}

// RecordLabelledChild takes the first recorded ancestor in Dispatch order. Once an ancestor
// supplies the tree, even a repository refusal must not send the child to root admission.
func (e *Engine) RecordLabelledChild(ctx context.Context, tx pgx.Tx, fact intake.DispatchIssue) (bool, error) {
	if !fact.HandedOver || !fact.ChildTodo() || !fact.UnderParentOfItsProject() {
		return false, nil
	}
	ancestor, err := e.store.Issue(ctx, tx, fact.Parent)
	if err != nil {
		return false, err
	}
	if ancestor == nil {
		for _, key := range fact.Ancestry {
			if key == fact.Parent {
				continue
			}
			ancestor, err = e.store.Issue(ctx, tx, key)
			if err != nil {
				return false, err
			}
			if ancestor != nil {
				break
			}
		}
	}
	if ancestor == nil {
		return false, nil
	}
	if ancestor.Tree != ancestor.Key {
		root, err := e.store.Issue(ctx, tx, ancestor.Tree)
		if err != nil {
			return false, err
		}
		if root != nil {
			ancestor = root
		}
	}
	if err := e.recordChild(ctx, tx, *ancestor, fact); err != nil {
		return true, err
	}
	if !record.ClosedRoot(*ancestor) {
		return true, nil
	}
	child, err := e.store.Issue(ctx, tx, fact.Key)
	if err != nil || child == nil {
		return true, err
	}
	inPlace, err := e.RequestInPlace(ctx, tx, *child)
	if err != nil || inPlace {
		return true, err
	}
	return true, e.KeepRequest(ctx, tx, *child, RequestOf(fact))
}

const unprovenTodoTold = "unproven-child-todo-told"

// TellUnprovenChildTodo tells who manages the child fact shows, where fact is a session's todo
// that Dispatch did not mark authorized (intake.DispatchIssue.UnprovenChildTodo), that the todo
// started nothing, and logs it at Warn: Dispatch marks a child's status write only in a project its
// parent-status rule lists, so in any other project every todo of an architect or the controller
// lands here, and nothing else shows that the child waits.
//
// A child of no live tree that Legion neither records nor was handed is a person's subtask outside
// Legion, and nobody is told of it.
func (e *Engine) TellUnprovenChildTodo(ctx context.Context, tx pgx.Tx, fact intake.DispatchIssue) error {
	if !fact.UnprovenChildTodo() {
		return nil
	}
	on, architect, err := e.unprovenTodoOwner(ctx, tx, fact)
	if err != nil || on == "" {
		return err
	}
	seq := fact.Seq
	if !fact.StatusChanged {
		seq = fact.StatusSourceSeq
	}
	fresh, err := e.store.MarkProcessed(ctx, tx, unprovenTodoTold, fmt.Sprintf("%s:%d", fact.Key, seq))
	if err != nil || !fresh {
		return err
	}
	project := claim.ProjectOfKey(fact.Key)
	reason := fmt.Sprintf("%s is todo, but it started nothing: session %s set it at Dispatch sequence %d, and Dispatch did not mark the change authorized. "+
		"A person's todo starts it. Its managing architect's or the controller's todo starts it only once the operator lists project %s in "+
		"Dispatch's parent-status rule (DISPATCH_PARENT_STATUS_RULE_PROJECTS).", fact.Key, fact.ActorSession, seq, project)
	told := "controller"
	if architect {
		told = "architect of " + on
	}
	e.warnOnCommit(ctx, "workflow: a session's todo on a child started nothing: Dispatch did not mark it authorized",
		"issue", fact.Key, "session", fact.ActorSession, "sequence", seq, "told", told)
	if architect {
		return e.notice(ctx, tx, on, record.Notice{Kind: record.ChildReleaseStalledNotice, Role: claim.RoleArchitect, Reason: reason})
	}
	return e.enqueue(ctx, tx, on, record.ControllerNotice{Kind: record.ChildReleaseStalledNotice, Reason: reason})
}

// unprovenTodoOwner puts an architect's notice on the child's parent rather than the child, so the
// owner walk starts at the architect that manages the child.
func (e *Engine) unprovenTodoOwner(ctx context.Context, tx pgx.Tx, fact intake.DispatchIssue) (string, bool, error) {
	parent, err := e.store.Issue(ctx, tx, fact.Parent)
	if err != nil {
		return "", false, err
	}
	if parent != nil {
		root, err := e.liveRoot(ctx, tx, parent.Tree)
		if err != nil {
			return "", false, err
		}
		if root != nil {
			return parent.Key, true, nil
		}
	}
	child, err := e.store.Issue(ctx, tx, fact.Key)
	if err != nil {
		return "", false, err
	}
	if child != nil {
		root, err := e.liveRoot(ctx, tx, child.Tree)
		if err != nil {
			return "", false, err
		}
		if root != nil {
			return child.Tree, true, nil
		}
	}
	if child != nil || fact.HandedOver {
		return fact.Key, false, nil
	}
	return "", false, nil
}

func (e *Engine) liveRoot(ctx context.Context, tx pgx.Tx, tree string) (*record.Issue, error) {
	root, err := e.store.Issue(ctx, tx, tree)
	if err != nil || root == nil {
		return nil, err
	}
	live, err := record.TreeLive(ctx, e.store, tx, *root, e.cfg.Steps)
	if err != nil || !live {
		return nil, err
	}
	return root, nil
}

// First entry draws issue experiments in the same transaction as the issue record.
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
	return e.drawExperiments(ctx, tx, fact.Key)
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

// recordedResolution is the repository an issue was first recorded on, which a re-entered or
// adopted record keeps.
func recordedResolution(issue record.Issue) Resolution {
	return Resolution{Repo: issue.Repo, DefaultBranch: issue.DefaultBranch, GitHubRepo: issue.GitHubRepo}
}

// The new generation fences work queued by the child's previous run. A todo on an already
// running change does not replace that change or the request it carries.
//
// An open production check keeps its look and can still accept a report for that look, but
// its old task must not reach a worker of the new run.
func (e *Engine) ReenterChild(ctx context.Context, tx pgx.Tx, child record.Issue, fact intake.DispatchIssue) error {
	root, err := e.liveRoot(ctx, tx, child.Tree)
	if err != nil || root == nil {
		return err
	}
	if runsNextChange(child) {
		return e.keepNextChange(ctx, tx, child, fact)
	}
	next := child.Generation + 1
	// The worker of the phase the child was taken out of may still finish its old turn, but its
	// completion serves the generation it took and the API refuses it once this generation begins.
	// Roles that finished earlier phases of the run stay in whatever state they stood in: this
	// re-entry starts and stops none of them, so for a child that had left the workflow each is as
	// workflow's leave and what came after it left it. The new run's starts hand each its task;
	// whether a start brings a stopped claim back is supervise's table to decide, and a start
	// resumes the recorded session, or a new one once supervise's Machine.forgetSession has dropped
	// it. These starts ask for no new session themselves, and decide nothing.
	if err := e.RetireOpenLook(ctx, tx, child.Key); err != nil {
		return err
	}
	if err := e.EndOpenRetro(ctx, tx, child, record.RetroEndTodo); err != nil {
		return err
	}
	if err := e.ClearGeneration(ctx, tx, child, e.now()); err != nil {
		return err
	}
	// Re-admission by a person or the controller gives each claim one fresh launch-failure
	// window. The first-phase starts carry that reset; a recorded architect request does not.
	readmitted := fact.Requester != claim.RoleArchitect
	if err := e.enterChild(ctx, tx, *root, fact, next, readmitted, recordedResolution(child)); err != nil {
		return err
	}
	if err := e.CarryOpenRequests(ctx, tx, child.Key, next); err != nil {
		return err
	}
	return e.notice(ctx, tx, child.Key, ChildReenteredNotice(child.Key, root.Key))
}

// A new member can wait at admitted before its tree opens. Re-entry fences the prior run's work
// and resets the claim's launch-failure window once for the Dispatch move.
//
// Admission reads the dependency mirror and the tree's approval once per project pass,
// not once per todo event. The child waits in admitted until those conditions and the
// waiting line give it a slot.
//
// It draws nothing: the one entry the daemon holds no record of the child before is
// recordChild's, which draws that child's issue-unit experiments in this same transaction once
// this has recorded it.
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

// drawExperiments draws every issue-unit experiment the project declares (Config.Experiments)
// for issue and records the answers against its own key, in the caller's transaction
// (experiment.DrawAndRecord): one answer per experiment, under the mode the project declares it
// at and at this engine's clock. The tree-unit experiments of the tree the issue stands in are
// no part of this: they are drawn once for the whole tree, when the tree is opened (admit's
// promoteHolds).
func (e *Engine) drawExperiments(ctx context.Context, tx pgx.Tx, issue string) error {
	return experiment.DrawAndRecord(ctx, tx, e.store, issue, e.cfg.Experiments, config.ExperimentIssue, e.cfg.ExperimentSource, e.now())
}

// treeMembers is every issue of root's tree, the root included, read by tree (record.Store.TreeIssues),
// never from the project's whole record.
func (e *Engine) treeMembers(ctx context.Context, tx pgx.Tx, root record.Issue) ([]record.Issue, error) {
	return e.store.TreeIssues(ctx, tx, root.Tree)
}
