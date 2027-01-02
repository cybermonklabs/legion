package workflow

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/experiment"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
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
	if err := store.LockNativeTaskIssue(ctx, tx, fact.Key); err != nil {
		return false, err
	}
	if current, err := e.store.Issue(ctx, tx, fact.Key); err != nil || current != nil {
		return current != nil, err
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

// BoundReopen is the decision to place an issue in its Dispatch task parent's tree.
// The caller holds the admission lock and keeps this decision in the transaction that read it.
type BoundReopen struct {
	root       record.Issue
	moving     []record.Issue
	repository Resolution
	Waiting    string
	RetryAt    time.Time
}

// PlanBoundReopen checks the current tree and the work it still holds before moving any issue.
func (e *Engine) PlanBoundReopen(ctx context.Context, tx pgx.Tx, child *record.Issue, fact intake.DispatchIssue) (*BoundReopen, error) {
	if !fact.UnderParentOfItsProject() || !fact.TaskBoundKnown || !fact.TaskBound ||
		fact.Status != "todo" && !fact.HasAncestorReopen() {
		return nil, nil
	}
	if child == nil && fact.Status != "todo" && !fact.HandedOver {
		return nil, nil
	}
	if child != nil && (!child.Behind(fact.Seq) ||
		(claim.IsTreeRoot(child.Key, child.Tree) && (!fact.HandedOver || !child.Readmittable())) ||
		(!claim.IsTreeRoot(child.Key, child.Tree) && child.Phase != phase.Done)) {
		return nil, nil
	}
	reopening := fact.HasAncestorReopen() || len(fact.ReopenedAncestors) != 0
	parent, err := e.store.Issue(ctx, tx, fact.Parent)
	if err != nil {
		return nil, err
	}
	if parent == nil {
		if !reopening {
			return nil, nil
		}
		return &BoundReopen{Waiting: "the bound parent has no admission record"}, nil
	}
	if child != nil && parent.Tree == child.Tree {
		return nil, nil
	}
	if child != nil && !fact.HasAncestorReopen() {
		if _, proven := fact.ReadmissionSeq(); !proven {
			return &BoundReopen{Waiting: "the child's move to todo needs proof"}, nil
		}
	}
	root, err := e.store.Issue(ctx, tx, parent.Tree)
	if err != nil {
		return nil, err
	}
	if root == nil || parent.StoppedBy != "" || record.OutOfWorkflow(parent.Status) {
		if !reopening {
			return nil, nil
		}
		return &BoundReopen{Waiting: "the bound parent is outside its live tree"}, nil
	}
	live, err := record.TreeLive(ctx, e.store, tx, *root, e.cfg.Steps)
	if err != nil {
		return nil, err
	}
	if !live {
		if child == nil && !reopening && root.Phase == phase.Done {
			return nil, nil
		}
		return &BoundReopen{Waiting: "the bound parent's tree is not live"}, nil
	}
	join := &BoundReopen{root: *root}
	project, err := claim.ProjectToken(root.Project)
	if err != nil {
		return nil, err
	}
	if child == nil {
		if err := store.LockNativeTaskIssue(ctx, tx, fact.Key); err != nil {
			return nil, err
		}
		latest, err := e.store.Issue(ctx, tx, fact.Key)
		if err != nil {
			return nil, err
		}
		if latest != nil {
			return &BoundReopen{Waiting: "the issue gained a record during admission"}, nil
		}
		join.repository, err = e.ResolveIssueRepository(fact)
		if err != nil {
			return nil, err
		}
		if join.repository.Refusal != "" {
			return &BoundReopen{Waiting: join.repository.Refusal}, nil
		}
	} else {
		join.moving = []record.Issue{*child}
		formerRoot := claim.IsTreeRoot(child.Key, child.Tree)
		if formerRoot {
			join.moving, err = e.store.TreeIssues(ctx, tx, child.Tree)
			if err != nil {
				return nil, err
			}
		}
		slices.SortFunc(join.moving, func(a, b record.Issue) int { return strings.Compare(a.Key, b.Key) })
		for _, member := range join.moving {
			if err := e.store.KeepIssue(ctx, tx, member); err != nil {
				return nil, err
			}
			if record.Lingering(member, e.now()) {
				return &BoundReopen{Waiting: "the former tree still lingers", RetryAt: *member.LingerUntil}, nil
			}
			if member.Phase != phase.Done || !record.OutOfWorkflow(member.Status) {
				return &BoundReopen{Waiting: "the former tree still has unfinished work"}, nil
			}
		}
		if formerRoot {
			_, err := treelifecycle.BindWork(ctx, tx, project, child.Tree)
			switch {
			case err == nil, errors.Is(err, treelifecycle.ErrCleanupReserved):
				return &BoundReopen{Waiting: "the former tree's cleanup has not completed"}, nil
			case !errors.Is(err, treelifecycle.ErrLifecycleAbsent) && !errors.Is(err, treelifecycle.ErrLifecycleClosed):
				return nil, err
			}
		}
	}
	keys := make([]string, 0, max(1, len(join.moving)))
	for _, member := range join.moving {
		keys = append(keys, member.Key)
	}
	if len(keys) == 0 {
		keys = append(keys, fact.Key)
	}
	claims, err := store.LockMovingIssueClaims(ctx, tx, root.Project, project, keys)
	if err != nil {
		return nil, err
	}
	for _, kept := range claims {
		if kept.Live() {
			return &BoundReopen{Waiting: "a moving issue still holds work in a claim"}, nil
		}
	}
	var held bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from slots where issue = any($1))
		or exists (select 1 from issue_holds where issue = any($1))`, keys).Scan(&held); err != nil {
		return nil, err
	}
	if held {
		return &BoundReopen{Waiting: "a moving issue still has a slot or a hold"}, nil
	}
	return join, nil
}

// EnterBoundReopen applies a validated move after custody has settled any stop on the deciding issue.
func (e *Engine) EnterBoundReopen(ctx context.Context, tx pgx.Tx, join BoundReopen, fact intake.DispatchIssue) error {
	current, err := e.store.Issue(ctx, tx, fact.Key)
	if err != nil {
		return err
	}
	if current != nil && (current.StoppedBy != "" || current.Generation == math.MaxUint64) {
		return fmt.Errorf("enter bound issue %s at revision %d: its stop or generation prevents entry", fact.Key, fact.Seq)
	}
	for _, member := range join.moving {
		if member.Key != fact.Key {
			member.Tree, member.TreeGeneration = join.root.Tree, join.root.TreeRun()
			member.Ancestry = nil
			if err := e.WriteIssue(ctx, tx, member); err != nil {
				return err
			}
		}
	}
	generation := join.root.TreeRun()
	resolution := join.repository
	if current != nil {
		generation, resolution = current.Generation+1, recordedResolution(*current)
		if err := e.RetireOpenLook(ctx, tx, current.Key); err != nil {
			return err
		}
		if err := e.EndOpenRetro(ctx, tx, *current, record.RetroEndTodo); err != nil {
			return err
		}
		if err := e.ClearGeneration(ctx, tx, *current, e.now()); err != nil {
			return err
		}
		if err := record.ForgetPodFailures(ctx, tx, current.Key); err != nil {
			return err
		}
	}
	entered := childRecord(join.root, fact, current, generation, current != nil || fact.HasAncestorReopen(), resolution)
	entered.TreeGeneration = join.root.TreeRun()
	if fact.HasAncestorReopen() {
		entered.ReadmittedSeq = fact.AncestorReopenSeq
		if current == nil {
			entered.Status = "todo"
		}
	}
	if err := e.WriteIssue(ctx, tx, entered); err != nil {
		return err
	}
	if current == nil {
		e.HearRepository(ctx, resolution.GitHubRepo)
		if err := experiment.DrawAndRecord(ctx, tx, e.store, fact.Key, e.cfg.Experiments, config.ExperimentIssue, e.cfg.ExperimentSource, e.now(), fact.CreatedAt); err != nil {
			return err
		}
	}
	e.logOnCommit(ctx, "workflow: a reopened issue joined its bound parent's tree", "issue", fact.Key, "tree", join.root.Tree, "generation", generation)
	return nil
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
