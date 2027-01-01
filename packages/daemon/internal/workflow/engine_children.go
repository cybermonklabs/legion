package workflow

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/experiment"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func (e *Engine) recordChildUnderLiveTree(ctx context.Context, tx pgx.Tx, fact intake.DispatchIssue) (intake.Result, error) {
	recorded, err := e.RecordChildAdmission(ctx, tx, fact)
	if err != nil || !recorded {
		return intake.Result{}, err
	}
	runs, err := factRunsOf(ctx)
	if err != nil {
		return intake.Result{}, err
	}
	runs.parentChanged = true
	return intake.Result{}, nil
}

// RecordChildAdmission gives a child its existing parent and tree in the admission records.
func (e *Engine) RecordChildAdmission(ctx context.Context, tx pgx.Tx, fact intake.DispatchIssue) (bool, error) {
	if fact.Status != "todo" || fact.Parent == "" {
		return false, nil
	}
	parent, err := e.store.Issue(ctx, tx, fact.Parent)
	if err != nil || parent == nil {
		return false, err
	}
	root, err := e.store.Issue(ctx, tx, parent.Tree)
	if err != nil || root == nil {
		return false, err
	}
	live, err := record.TreeLive(ctx, e.store, tx, *root, e.cfg.Steps)
	if err != nil || !live {
		return false, err
	}
	resolution, err := e.ResolveIssueRepository(fact)
	if err != nil {
		return false, err
	}
	if resolution.Refusal != "" {
		return false, e.refuseChild(ctx, tx, *root, fact.Key, fact.Parent, fact.ResolvedRepo, resolution)
	}
	if err := e.enterChild(ctx, tx, *root, fact, nil, root.TreeRun(), false, resolution); err != nil {
		return false, err
	}
	e.HearRepository(ctx, resolution.GitHubRepo)
	if err := experiment.DrawAndRecord(ctx, tx, e.store, fact.Key, e.cfg.Experiments, config.ExperimentIssue, e.cfg.ExperimentSource, e.now(), fact.CreatedAt); err != nil {
		return false, err
	}
	return true, nil
}

// RecordedFact is the fact that the record of an issue holds already. Dispatch shows nothing with it, so its priorities are not
// those of its sequence.
func RecordedFact(issue record.Issue) intake.DispatchIssue {
	fact := intake.DispatchIssue{
		Recorded: true, Key: issue.Key, Seq: issue.LastDispatchSeq, Status: issue.Status, Title: issue.Title,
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

// ReadmissionOf is the move back to todo that a re-admission or re-entry of issue on fact records:
// the move the fact proves, or else the move that opened the todo the record already holds
// (record.Issue.TodoMoveSeq). Nothing else proves which move opened the issue's current todo.
func ReadmissionOf(issue record.Issue, fact intake.DispatchIssue) (int64, bool) {
	if move, proven := fact.ReadmissionSeq(); proven {
		return move, true
	}
	if fact.Status == "todo" && issue.DispatchStatus == "todo" && issue.TodoMoveSeq > 0 {
		return issue.TodoMoveSeq, true
	}
	return 0, false
}

// RereadOnCommit asks the issue reconcile, once the transaction commits, to read the issue again,
// so that its Dispatch event log proves the move back to todo its re-admission records.
func (e *Engine) RereadOnCommit(ctx context.Context, key string) {
	if reread := e.cfg.RereadIssue; reread != nil {
		pg.OnCommit(ctx, func() { reread(key) })
	}
}

const unprovenReentryLine = "workflow: a child stays out of its tree on a todo whose move back to todo nothing proves; the issue reconcile reads its Dispatch event log for that move"

func (e *Engine) ReenterChild(ctx context.Context, tx pgx.Tx, child record.Issue, fact intake.DispatchIssue) error {
	return e.reenterChild(ctx, tx, child, fact, nil)
}

func (e *Engine) reenterChild(ctx context.Context, tx pgx.Tx, child record.Issue, fact intake.DispatchIssue, retained []int64) error {
	if childChangeRequested(child, fact) {
		return e.startChildChange(ctx, tx, child, fact, retained)
	}
	root, err := e.store.Issue(ctx, tx, child.Tree)
	if err != nil || root == nil {
		return err
	}
	live, err := record.TreeLive(ctx, e.store, tx, *root, e.cfg.Steps)
	if err != nil || !live {
		return err
	}
	if len(retained) == 0 && RunsNextChange(child) {
		return e.keepNextChange(ctx, tx, child, fact)
	}
	move, proven := ReadmissionOf(child, fact)
	if !proven {
		e.logOnCommit(ctx, unprovenReentryLine, "issue", child.Key, "seq", fact.Seq)
		e.RereadOnCommit(ctx, child.Key)
		return nil
	}
	fact.TodoMoveSeq = move
	next := child.Generation + 1
	if err := e.RetireOpenLook(ctx, tx, child.Key); err != nil {
		return err
	}
	if err := e.EndOpenRetro(ctx, tx, child, record.RetroEndTodo); err != nil {
		return err
	}
	if err := record.ForgetPodFailures(ctx, tx, child.Key); err != nil {
		return err
	}
	if err := e.ClearGeneration(ctx, tx, child, e.now()); err != nil {
		return err
	}
	readmitted := fact.Requester != claim.RoleArchitect
	if err := e.enterChild(ctx, tx, *root, fact, &child, next, readmitted, recordedResolution(child)); err != nil {
		return err
	}
	if len(retained) != 0 {
		if err := e.store.CarryDefects(ctx, tx, child.Key, next, "", retained); err != nil {
			return err
		}
	}
	e.logOnCommit(ctx, "workflow: a child runs again", "issue", child.Key, "tree", root.Tree, "generation", next)
	return nil
}

func childChangeRequested(child record.Issue, fact intake.DispatchIssue) bool {
	return taskSynchronize && child.Parent != nil && !claim.IsTreeRoot(child.Key, child.Tree) && child.ClosedOnChecksAt != nil &&
		child.Phase == phase.Done && child.Status == record.DoneStatus && fact.Status == "todo" && (fact.ActorSession == "" || controllerStatusWrite(fact))
}

func (e *Engine) startChildChange(ctx context.Context, tx pgx.Tx, child record.Issue, fact intake.DispatchIssue, retained []int64) error {
	move, proven := ReadmissionOf(child, fact)
	if !proven {
		e.logOnCommit(ctx, unprovenReentryLine, "issue", child.Key, "seq", fact.Seq)
		e.RereadOnCommit(ctx, child.Key)
		return nil
	}
	child.Title, child.Rank = fact.Title, fact.Rank
	if !fact.Recorded {
		child.ShowPriority(fact.Priority, fact.Resolved, fact.Seq)
	}
	child.Status, child.DispatchStatus = "todo", "todo"
	child.TodoMoveSeq = max(child.TodoMoveSeq, move)
	child.LastDispatchSeq = max(child.LastDispatchSeq, fact.Seq)
	if err := e.WriteIssue(ctx, tx, child); err != nil {
		return err
	}
	request := RequestOf(fact)
	request.retainedChecks = retained
	started, err := e.StartRequestedChange(ctx, tx, child.Key, request, ChangePlace{})
	if err != nil || started == nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: a child runs again for its next change", "issue", child.Key, "tree", started.Tree, "generation", started.Generation)
	return nil
}

const reopenedChildReentryLine = "workflow: a member Dispatch's parent-status rule reopened re-enters its tree at the rule's status"

// ReenterReopenedChild re-enters child, a closed member of a live tree that Dispatch's parent-status
// rule reopened to an active status in the write that reopened an issue below it (fact.AncestorReopenSeq,
// INFRA-3570 R41), at its next generation. It keeps the rule's status, so its start writes no status
// (R48), and the completed tasks of its plan stand in Dispatch. While the tree is not live it changes
// nothing and reports false; a later read of the member, once the root is re-admitted, re-enters it.
func (e *Engine) ReenterReopenedChild(ctx context.Context, tx pgx.Tx, child record.Issue, fact intake.DispatchIssue) (bool, error) {
	root, err := e.store.Issue(ctx, tx, child.Tree)
	if err != nil || root == nil {
		return false, err
	}
	live, err := record.TreeLive(ctx, e.store, tx, *root, e.cfg.Steps)
	if err != nil || !live {
		return false, err
	}
	next := child.Generation + 1
	if err := e.RetireOpenLook(ctx, tx, child.Key); err != nil {
		return false, err
	}
	if err := e.EndOpenRetro(ctx, tx, child, record.RetroEndTodo); err != nil {
		return false, err
	}
	if err := e.ClearGeneration(ctx, tx, child, e.now()); err != nil {
		return false, err
	}
	entered := childRecord(*root, fact, &child, next, true, recordedResolution(child))
	entered.ReadmittedSeq = fact.AncestorReopenSeq
	if err := e.WriteIssue(ctx, tx, entered); err != nil {
		return false, err
	}
	e.logOnCommit(ctx, reopenedChildReentryLine, "issue", child.Key, "tree", root.Key, "status", fact.Status,
		"reopened", fact.AncestorReopenSeq, "generation", next)
	return true, nil
}

func (e *Engine) enterChild(ctx context.Context, tx pgx.Tx, root record.Issue, fact intake.DispatchIssue, recorded *record.Issue, generation uint64,
	readmitted bool, at Resolution) error {
	return e.WriteIssue(ctx, tx, childRecord(root, fact, recorded, generation, readmitted, at))
}

func childRecord(root record.Issue, fact intake.DispatchIssue, recorded *record.Issue, generation uint64, readmitted bool, at Resolution) record.Issue {
	parentKey := fact.Parent
	child := record.Issue{Key: fact.Key, Tree: root.Tree, Project: root.Project, Title: fact.Title, Parent: &parentKey, OwnState: record.IssueAdmitted,
		Generation: generation, Status: fact.Status, Rank: fact.Rank, HandedOver: fact.HandedOver, LastDispatchSeq: fact.Seq, DispatchStatus: fact.Status,
		TodoMoveSeq: fact.TodoMove(), Repo: at.Repo, DefaultBranch: at.DefaultBranch, GitHubRepo: at.GitHubRepo}
	if recorded != nil {
		child.RowVersion = recorded.RowVersion
		child.Priority, child.Resolved, child.PrioritySeq = recorded.Priority, recorded.Resolved, recorded.PrioritySeq
	}
	if !fact.Recorded {
		child.ShowPriority(fact.Priority, fact.Resolved, fact.Seq)
	}
	if readmitted {
		child.ReadmittedGeneration = generation
		child.ReadmittedSeq, _ = fact.ReadmissionSeq()
	}
	return child
}

func (e *Engine) treeMembers(ctx context.Context, tx pgx.Tx, root record.Issue) ([]record.Issue, error) {
	return e.store.TreeIssues(ctx, tx, root.Tree)
}
