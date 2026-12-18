package workflow

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/experiment"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/treerule"
)

// recordChildUnderLiveTree owns the otherwise unrecorded-child edge from decision 13. Admission
// records only roots and orphans because this runs first in intake.ApplyFact.
//
// A todo records the child when a writer that sets a child todo wrote it (childWriteTaken): a
// person, a session that acts for its person, the daemon, the project controller or an architect
// of an issue above the child in its tree, or any writer Dispatch judged by its rights on a
// child's status. Another session's todo records nothing, and the tree's architect is told why.
// The boot's listing takes an unrecorded todo child's writer from its log, so its admission
// records the child by the same rule (the daemon's listedTodo).
func (e *Engine) recordChildUnderLiveTree(ctx context.Context, tx pgx.Tx, fact intake.DispatchIssue) (intake.Result, error) {
	if fact.Parent == "" {
		return intake.Result{}, nil
	}
	parent, err := e.store.Issue(ctx, tx, fact.Parent)
	if err != nil {
		return intake.Result{}, err
	}
	if parent == nil {
		if fact.Status != "todo" {
			return intake.Result{}, nil
		}
		return intake.Result{}, e.tellChildWaitsForParent(ctx, tx, fact)
	}
	root, live, err := e.liveTreeOf(ctx, tx, *parent)
	if err != nil || !live {
		return intake.Result{}, err
	}
	if fact.Status != "todo" {
		return intake.Result{}, nil
	}
	pending, err := record.ReassertedStatuses(ctx, e.store, tx, fact.Key)
	if err != nil || pending[fact.Status] {
		return intake.Result{}, err
	}
	if taken, err := e.childWriteTaken(ctx, tx, root.Key, fact.Parent, nil, fact); err != nil || !taken {
		if err != nil {
			return intake.Result{}, err
		}
		return intake.Result{}, e.tellTodoNotTaken(ctx, tx, parent.Key, fact)
	}
	return intake.Result{}, e.recordChild(ctx, tx, root, fact)
}

// liveTreeOf is the root of parent's tree, and whether that tree is live (record.TreeLive): a
// todo child under parent is the workflow's to record only then (recordChildUnderLiveTree).
func (e *Engine) liveTreeOf(ctx context.Context, tx pgx.Tx, parent record.Issue) (record.Issue, bool, error) {
	root, err := e.store.Issue(ctx, tx, parent.Tree)
	if err != nil || root == nil {
		return record.Issue{}, false, err
	}
	live, err := record.TreeLive(ctx, e.store, tx, *root, e.cfg.Steps)
	return *root, live, err
}

// ChildOfLiveTree says whether fact's issue, one the daemon holds no record of, stands under a
// recorded Dispatch parent whose tree is live: a child that only the workflow records, from a
// writer that may set a child todo (recordChildUnderLiveTree). Admission puts no root of its own
// for such a child that the workflow did not record, since its sweep would adopt that root into
// the same tree (adoptQueuedRoots) whoever set it todo.
func (e *Engine) ChildOfLiveTree(ctx context.Context, tx pgx.Tx, fact intake.DispatchIssue) (bool, error) {
	if fact.Parent == "" {
		return false, nil
	}
	parent, err := e.store.Issue(ctx, tx, fact.Parent)
	if err != nil || parent == nil {
		return false, err
	}
	_, live, err := e.liveTreeOf(ctx, tx, *parent)
	return live, err
}

// unrecordedAncestorBound bounds the walk up the copy of Dispatch for a recorded ancestor: a chain
// deeper than this is no tree the daemon runs.
const unrecordedAncestorBound = 64

// recordedChainBound bounds the walk up a tree's records from a child's parent to the tree's root
// (architectAbove): a tree deeper than this holds no architect the walk reads.
const recordedChainBound = 64

// tellChildWaitsForParent tells the architect of a live tree why fact's todo child, under a parent
// the daemon holds no record of, does not start: it walks the daemon's copy of Dispatch up from
// that parent to the first issue the daemon records, and, when that issue stands in a live tree,
// judges the todo's writer as an architect of that issue or above it (childWriteTaken). A todo the
// daemon would not take is said so (tellTodoNotTaken); one it would take waits for the parent,
// which records the child with it as the parent enters the tree (enterChild's read of the
// children that wait on it), and the notice names the parent to set todo. A chain that reaches no
// recorded issue of a live tree is no tree the daemon runs, so nobody is told.
func (e *Engine) tellChildWaitsForParent(ctx context.Context, tx pgx.Tx, fact intake.DispatchIssue) error {
	key := fact.Parent
	for range unrecordedAncestorBound {
		rows, err := e.store.DispatchIssuesOf(ctx, tx, []string{key})
		if err != nil || len(rows) == 0 || rows[0].Parent == "" {
			return err
		}
		key = rows[0].Parent
		ancestor, err := e.store.Issue(ctx, tx, key)
		if err != nil {
			return err
		}
		if ancestor == nil {
			continue
		}
		root, err := e.store.Issue(ctx, tx, ancestor.Tree)
		if err != nil || root == nil {
			return err
		}
		live, err := record.TreeLive(ctx, e.store, tx, *root, e.cfg.Steps)
		if err != nil || !live {
			return err
		}
		taken, err := e.childWriteTaken(ctx, tx, root.Key, ancestor.Key, nil, fact)
		if err != nil {
			return err
		}
		if !taken {
			return e.tellTodoNotTaken(ctx, tx, ancestor.Key, fact)
		}
		return e.notice(ctx, tx, ancestor.Key, record.Notice{Kind: "child-not-recorded", Role: claim.RoleArchitect,
			Reason: fmt.Sprintf("%s was set todo, but its parent %s is not in your tree, so %s waits for %s. Set %s todo in Dispatch: "+
				"the daemon records %s as it enters your tree, and %s with it.", fact.Key, fact.Parent, fact.Key, fact.Parent, fact.Parent, fact.Parent, fact.Key)})
	}
	return nil
}

// tellTodoNotTaken tells the architect of on, the recorded issue nearest above fact's child, that
// the daemon did not record the child, since the session that set it todo is no writer that sets
// a child todo, or set it from a status other than triage (childWriteTaken). Such a todo reaches
// the daemon only from a Dispatch that does not judge the child's status (the parent-status rule
// off for the project), which lets a writer with no right to it write any status, the architect
// among them. Only a person or the controller moves a child out of a person's park or back to
// triage (R35), so the notice sends the architect to them. A delivered write that did not move the
// status, such as a retitle of a todo child, set nothing todo: the todo's own event was judged when
// it came, so nobody is told again.
func (e *Engine) tellTodoNotTaken(ctx context.Context, tx pgx.Tx, on string, fact intake.DispatchIssue) error {
	if fact.Type != "" && !fact.StatusChanged {
		return nil
	}
	e.logOnCommit(ctx, "workflow: a session that sets no child todo set an unrecorded child todo; the daemon records nothing", "issue", fact.Key,
		"session", fact.ActorSession, "parent", fact.Parent, "seq", fact.Seq, "from", fact.StatusBefore)
	return e.notice(ctx, tx, on, record.Notice{Kind: "child-not-recorded", Role: claim.RoleArchitect,
		Reason: fmt.Sprintf("session %s set %s todo, and the daemon did not record %s: a person, the project controller, or the architect "+
			"of an issue above it in your tree from triage sets a child todo. If its work is wanted, ask a person or the project "+
			"controller to set %s todo.", fact.ActorSession, fact.Key, fact.Key, fact.Key)})
}

// childWriteTaken says whether the engine takes fact, a status write on child (nil for a child it
// holds no record of) under parent, in the live tree rooted at root, as written. A write that
// names no session (a person's, a session's that acts for its person, the daemon's own) is the
// workflow's to act on, and so is a write Dispatch judged by its rights on a child's status
// (intake.DispatchIssue.StatusRights). Any other session's write, which a Dispatch that does not
// judge the child's status lets through, the engine judges by its own copy of those rights (R35,
// design row 14): the project controller writes every status, and the architect of a recorded
// issue above the child in its tree (architectAbove) writes todo only from triage, where Dispatch
// takes it: the record's status for a child it records, and for one it does not the status the
// child's log shows before the todo (intake.DispatchIssue.StatusBefore).
func (e *Engine) childWriteTaken(ctx context.Context, tx pgx.Tx, root, parent string, child *record.Issue, fact intake.DispatchIssue) (bool, error) {
	if fact.ActorSession == "" || fact.StatusRights {
		return true, nil
	}
	controller, err := e.store.ControllerSession(ctx, tx, e.cfg.Project)
	if err != nil || controller == fact.ActorSession {
		return err == nil, err
	}
	from := fact.StatusBefore
	if child != nil {
		from = child.DispatchStatus
	}
	if fact.Status != "todo" || from != "triage" {
		return false, nil
	}
	return e.architectAbove(ctx, tx, root, parent, fact.ActorSession)
}

// architectAbove says whether session holds the architect claim of a recorded issue from parent up
// to root, the tree's root: the managing architect of a child under parent, as Dispatch walks the
// child's ancestors of its own project up to its Legion root (provenArchitectOver).
func (e *Engine) architectAbove(ctx context.Context, tx pgx.Tx, root, parent, session string) (bool, error) {
	project, err := claim.ProjectToken(e.cfg.Project)
	if err != nil {
		return false, err
	}
	key := parent
	for range recordedChainBound {
		token, err := claim.NewToken(project, key, claim.RoleArchitect)
		if err != nil {
			return false, err
		}
		current, _, err := e.store.ClaimSession(ctx, tx, token)
		if err != nil || current == session {
			return current == session, err
		}
		if key == root {
			return false, nil
		}
		above, err := e.store.Issue(ctx, tx, key)
		if err != nil || above == nil || above.Parent == nil {
			return false, err
		}
		key = *above.Parent
	}
	return false, nil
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
// above the child is told. A child Dispatch shows with no parent is a root in Dispatch, which
// admission, running after this handler, admits as a root of its own (treerule.ObserveChild), and a
// child whose tree is not live stays where it stands. fact carries the values the new generation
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
	if treerule.ShownAsRoot(treerule.Shown{Status: fact.Status, HandedOver: fact.HandedOver, Parent: fact.Parent}) {
		return nil
	}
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
	// The new run is the child's re-admission where a person or the controller moved it back to
	// todo, or admission promotes a child such a move stranded: its first phase's starts name it, so
	// each claim of the child starts the hour of its failed launches over once
	// (record.Issue.Readmitted). A todo the daemon wrote at an architect's request
	// (intake.DispatchIssue.Requester) is no such move: the count resets for a retry by a person or
	// the controller alone, as the architect's retry of a held phase resets nothing.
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
// a blocker it now waits on holds it like any other child's. readmitted says the run is a person's
// re-admission of the child (ReenterChild), which the record keeps as the generation it opened and
// the sequence of fact, the move (record.Issue.ReadmittedGeneration, ReadmittedSeq); a child
// entered for the first time or adopted is none.
//
// It is the one door every child enters its tree through — the managing architect's todo in
// Dispatch, a person's move of a child to todo, and a reopen through ReenterChild — and it starts
// nothing. A child is an issue the admission cap counts now, so what starts its first phase is
// its slot: it waits at phase.Admitted in the waiting line (record.Waiting), behind its tree's
// design gate and behind whatever unfinished Dispatch issue it names, and admission's promotion
// starts it (gateOpened) when the line reaches it. The gate and the blockers are therefore read
// where the line is read, once for the whole project, rather than here once per child.
//
// It draws nothing: the one entry the daemon holds no record of the child before is
// recordChild's, which draws that child's issue-unit experiments in this same transaction once
// this has recorded it.
//
// An entered child brings in the todo children that wait on it (readWaitingChildren): a child set
// todo before its parent entered the tree waits for its parent (tellChildWaitsForParent), and its
// todo makes no event again.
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
	if err := e.readWaitingChildren(ctx, tx, child.Key); err != nil {
		return err
	}
	members, err := e.store.TreeIssues(ctx, tx, root.Tree)
	if err != nil {
		return err
	}
	byKey := make(map[string]record.Issue, len(members))
	for _, member := range members {
		byKey[member.Key] = member
	}
	for _, ancestor := range record.Ancestors(child, byKey) {
		if record.Accepted(ancestor) {
			return e.notice(ctx, tx, child.Key, record.Notice{Kind: "child-status", Role: claim.RoleArchitect,
				Reason: fmt.Sprintf("%s is admitted under %s; it can start as its line, dependencies and capacity allow.", child.Key, ancestor.Key)})
		}
	}
	return nil
}

// readWaitingChildren asks, on the commit of parent's entry into its tree, for a read of each todo
// child the daemon's copy of Dispatch shows under parent with no record of its own
// (Config.ReadWaitingChildren). Such a child was set todo while parent had no record, so its todo
// recorded nothing and makes no event again; the read applies it as the boot's listing does, the
// writer of its todo read from its log, so the engine records it under parent by the rule its own
// event meets (childWriteTaken). Its own transaction does no I/O, so the read follows the commit.
func (e *Engine) readWaitingChildren(ctx context.Context, tx pgx.Tx, parent string) error {
	if e.cfg.ReadWaitingChildren == nil {
		return nil
	}
	children, err := e.store.DispatchChildren(ctx, tx, []string{parent})
	if err != nil {
		return err
	}
	var waiting []string
	for _, row := range children[parent] {
		if row.Status != "todo" {
			continue
		}
		recorded, err := e.store.Issue(ctx, tx, row.Key)
		if err != nil {
			return err
		}
		if recorded == nil {
			waiting = append(waiting, row.Key)
		}
	}
	if len(waiting) > 0 {
		pg.OnCommit(ctx, func() { e.cfg.ReadWaitingChildren(waiting) })
	}
	return nil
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
