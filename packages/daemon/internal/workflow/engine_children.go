package workflow

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/experiment"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// Admission records only roots and orphans because this runs first in intake.ApplyFact.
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

// unprovenTodoTold is the processed-event source that keeps TellUnprovenChildTodo to one notice
// per todo. Its event id is the child's key and the sequence of the status change that set the
// todo, so the engine and admission, which both meet one live event, and each later listing that
// shows the same todo again tell it once between them.
const unprovenTodoTold = "unproven-child-todo-told"

// TellUnprovenChildTodo tells who manages the child fact shows, where fact is a session's todo
// that Dispatch did not mark authorized (intake.DispatchIssue.UnprovenChildTodo), that the todo
// started nothing, and logs it at Warn: Dispatch marks a child's status write only in a project its
// parent-status rule lists, so in any other project every todo of an architect or the controller
// lands here, and nothing else shows that the child waits.
//
// The notice goes to the architect that owns the child's parent where the record holds that parent
// in a live tree, else to the architect of the child's own live tree, else to the project's
// controller for a child Legion holds, recorded or handed over to it (unprovenTodoOwner). A child of
// no live tree that Legion neither records nor was handed is a person's subtask outside Legion, and
// nobody is told of it.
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
	project, _, _ := strings.Cut(fact.Key, "-")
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
		return e.notice(ctx, tx, on, record.Notice{Kind: "child-release-stalled", Role: claim.RoleArchitect, Reason: reason})
	}
	return e.enqueue(ctx, tx, on, record.ControllerNotice{Kind: "child-release-stalled", Reason: reason})
}

// unprovenTodoOwner is the issue TellUnprovenChildTodo queues its notice on, and whether the notice
// is an architect's. An architect's goes on the child's parent where the record holds the parent in
// a live tree, so the owner walk starts at the architect that manages the child, and else on the
// root of the child's own live tree. The controller's goes on the child, where the record holds the
// child or Dispatch shows it handed over to Legion. "" is nobody to tell.
func (e *Engine) unprovenTodoOwner(ctx context.Context, tx pgx.Tx, fact intake.DispatchIssue) (string, bool, error) {
	parent, err := e.store.Issue(ctx, tx, fact.Parent)
	if err != nil {
		return "", false, err
	}
	if parent != nil {
		live, err := e.treeLiveOf(ctx, tx, parent.Tree)
		if err != nil {
			return "", false, err
		}
		if live {
			return parent.Key, true, nil
		}
	}
	child, err := e.store.Issue(ctx, tx, fact.Key)
	if err != nil {
		return "", false, err
	}
	if child != nil {
		live, err := e.treeLiveOf(ctx, tx, child.Tree)
		if err != nil {
			return "", false, err
		}
		if live {
			return child.Tree, true, nil
		}
	}
	if child != nil || fact.HandedOver {
		return fact.Key, false, nil
	}
	return "", false, nil
}

// treeLiveOf says whether the tree rooted at tree is live (record.TreeLive), false where the record
// holds no such root.
func (e *Engine) treeLiveOf(ctx context.Context, tx pgx.Tx, tree string) (bool, error) {
	root, err := e.store.Issue(ctx, tx, tree)
	if err != nil || root == nil {
		return false, err
	}
	return record.TreeLive(ctx, e.store, tx, *root, e.cfg.Steps)
}

// recordChild records an unrecorded todo child under root's live tree on the repository its event
// resolves to, or, when that is none or one GitHub does not answer for as a repository a role App
// reaches, records nothing and says why on the child and to the architect that owns its parent
// (refuseChild). A child recorded on a repository nothing named before has that repository heard
// and cached from here (Config.HearRepository).
//
// The daemon holds no record of this child, so this entry is the one moment the issue-unit
// experiments the project declares are drawn for it (drawExperiments), in the transaction that
// records it: a draw covers a unit from the moment the daemon records that unit, so a re-entry, a
// rerun and an adoption, each of a record the daemon already holds, draw nothing, and an
// experiment declared after a child was recorded never reaches it.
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

// enterChild records a todo child under root's live tree, admitted at generation on the
// repository at names, at its default branch and with GitHub's spelling of it. A re-entered child
// keeps the repository it was first recorded with, but not the mark of a run it had before
// (record.Issue.TakenBack): the run this opens is a new one, which has stood in no phase yet, and
// a blocker it now waits on holds it like any other child's. The re-admission mark names
// both the generation and the Dispatch move so a retry of the same fact cannot reset
// a claim's launch-failure window again. A first entry or an adoption is not a re-admission.
//
// Admission reads the dependency mirror and the tree's approval once per project pass,
// not once per todo event. The child waits in admitted until those conditions and the
// waiting line give it a slot. An accepted ancestor holds it during retro or merging;
// the child-status notice explains the hold without undoing the Dispatch todo.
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
	if err := e.WriteIssue(ctx, tx, child); err != nil {
		return err
	}
	ancestor, err := record.AcceptedAncestorOf(ctx, e.store, tx, root.Tree, child.Key, parentKey)
	if err != nil || ancestor == "" {
		return err
	}
	return e.notice(ctx, tx, child.Key, ChildUnderAcceptedParentNotice(child.Key, ancestor))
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
