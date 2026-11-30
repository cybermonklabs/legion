package api

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// completionPosition is where issue key stands as the completion route reads it, in one repeatable-read
// snapshot: the issue record, its tree's generation (the root's) and whether the tree lingers, the
// task of its plan whose step completes (completingTask; "" for an issue with no plan rows at its
// generation, which walks today's line), its pass — that task's count of returns to an earlier
// step, which an issue with no plan rows keeps on its implementer's row
// (record.ImplementerCounts), which tells each implementing, testing, and reviewing pass from the
// last — the handoff record the implementer last named for a file-backed phase
// (record.PhaseRow.LastHandoff), the phase entry the completing role's current phase is on
// (record.PhaseRow.Entry, 0 on a row no start has stamped) and whether the start that raised it
// moved the issue back (record.PhaseRow.EntryMovedBack), whether that role's row records its
// completion of its current phase (record.PhaseRow.Completed, which the owed route reads and the
// completion route does not), its pull request record, nil while none is recorded — the
// completion route judges the head a completion names against it, and the owed route reads it in
// merging, where a merged pull request is what finishes the phase (record.MergedInMerging), and for
// the merge forward that holds the asking role (record.MergeForwardHolds) — its production check,
// nil while none was ever opened, the record of its newest run that holds a retro Legion opened
// after the issue's close (record.RunRetro.AfterClose), open or ended, nil while no close opened
// one, and stepClaim, the claim the role's row names while that row runs a step of the plan
// (record.PhaseRow.Claim, set with StepTask), "" for a row that runs no step. The owed route holds
// the asking claim to stepClaim as the completion route holds a completion to it (workflow's
// HANDOFF_NOT_THE_STEPS_WORKER), from the row it reads in the same snapshot.
//
// Of a plan of any count of tasks, one among them, the task is named in ofTask, and the position is
// that task's: issue stands where the issue stands for that task alone (standingOfTask), the pass
// is that task's, the pull request is that task's own row among the issue's rows
// (record.Store.TaskPullRequestRows), which for the one task of a plan of one is the issue's merge
// pull request, and branch its branch (record.PlanTask.BranchOf). noStep says the completion is of
// no task of the plan, and of no phase of it. Of an issue with no plan rows, ofTask is "", branch
// the issue's own and the pull request the issue's own row, as before tasks.
type completionPosition struct {
	issue          *record.Issue
	treeGeneration uint64
	lingers        bool
	task           string
	ofTask         string
	noStep         bool
	branch         string
	pass           int
	entry          int64
	entryMovedBack bool
	completed      bool
	lastHandoff    string
	pullRequest    *record.PullRequest
	check          *record.ProductionCheck
	stepClaim      claim.Token
	retro          *record.RunRetro
}

// handoffPosition reads key's position (completionPosition) for role and the claim completing, the
// completing claim or the claim asking what it owes, whose phases row names the entry it was last
// raised to and whether it has completed; an issue the workflow does not record is a position with
// no issue and no error. The pull request is its row alone among the issue's task rows
// (record.Store.TaskPullRequestRows): each route reads its head and its state and writes nothing of
// it.
func (s *server) handoffPosition(ctx context.Context, key string, role claim.Role, completing claim.Token) (completionPosition, error) {
	var position completionPosition
	err := store.TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly, IsoLevel: pgx.RepeatableRead}, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := s.records.Issue(ctx, tx, key)
		if err != nil || issue == nil {
			return err
		}
		root := issue
		if !claim.IsTreeRoot(issue.Key, issue.Tree) {
			if root, err = s.records.Issue(ctx, tx, issue.Tree); err != nil {
				return err
			}
			if root == nil {
				return fmt.Errorf("the tree root %s of %s is not recorded", issue.Tree, issue.Key)
			}
		}
		rows, err := s.records.Phases(ctx, tx, key)
		if err != nil {
			return err
		}
		row := record.PhaseRowOf(rows, role)
		stored, err := s.records.Plan(ctx, tx, key, issue.Generation)
		if err != nil {
			return err
		}
		var stepClaim claim.Token
		if row.StepTask != "" {
			stepClaim = row.Claim
		}
		pos := completionPosition{issue: issue, treeGeneration: root.Generation, lingers: root.Lingers(), branch: claim.IssueBranch(key),
			lastHandoff: record.PhaseRowOf(rows, claim.RoleImplementer).LastHandoff, entry: row.Entry, entryMovedBack: row.EntryMovedBack,
			completed: row.Completed(), stepClaim: stepClaim}
		counts := record.ImplementerCounts(rows)
		if stored != nil {
			task, act, ok, err := s.completingTask(ctx, tx, *issue, stored, rows, completing)
			switch {
			case err != nil:
				return err
			case !ok:
				pos.noStep = true
			default:
				standing := *issue
				standing.Phase, standing.Hold = standingOfTask(*issue, task, act)
				pos.issue, pos.task, pos.ofTask, pos.branch = &standing, task.Task, task.Task, task.BranchOf(key)
				counts = task.Counts
			}
		}
		pos.pass = counts.Pass
		if !pos.noStep {
			prs, err := s.records.TaskPullRequestRows(ctx, tx, key)
			if err != nil {
				return err
			}
			if at := slices.IndexFunc(prs, func(pr record.PullRequest) bool { return pr.Task == pos.task }); at >= 0 {
				pr := prs[at]
				pos.pullRequest = &pr
			}
		}
		if pos.check, err = s.records.ProductionCheck(ctx, tx, key); err != nil {
			return err
		}
		if pos.retro, err = s.records.NewestRetroAfterClose(ctx, tx, key); err != nil {
			return err
		}
		position = pos
		return nil
	})
	return position, err
}

// completingTask is the task of stored, the plan of issue's run, whose step the claim completing
// completes, and the act that task stands at, nil for a task at no act: the task of the running
// step the claim's agent works (record.Issue.StepOfAgent), which is that act; for an agent that
// works none, the task of the step the latest phases row of rows that names the claim runs
// (latestStepTask), which a completion reports that arrives after its step ended or before its
// start was delivered; and for a claim that no row names a step for, the task that merges
// (record.StoredPlan.MergingTask), whose work a row raised before the plan is of. The act of a task
// whose step the agent does not work is read from the act of each task (record.Store.TaskActs).
// ok is false where none of these is a task of stored: the completion is of no step of the plan.
func (s *server) completingTask(ctx context.Context, tx pgx.Tx, issue record.Issue, stored *record.StoredPlan, rows []record.PhaseRow, completing claim.Token) (record.PlanTask, *record.RunningStep, bool, error) {
	_, agent, _ := completing.Cut()
	if step, running := issue.StepOfAgent(agent); running {
		task, ok := stored.TaskOf(step.Task)
		return task, &step, ok, nil
	}
	id := latestStepTask(rows, completing)
	if id == "" {
		id, _ = stored.MergingTask()
	}
	task, ok := stored.TaskOf(id)
	if !ok {
		return record.PlanTask{}, nil, false, nil
	}
	acts, err := s.records.TaskActs(ctx, tx, issue)
	if err != nil {
		return record.PlanTask{}, nil, false, err
	}
	if at := slices.IndexFunc(acts, func(act record.RunningStep) bool { return act.Task == id }); at >= 0 {
		return task, &acts[at], true, nil
	}
	return task, nil, true, nil
}

// latestStepTask is the task of the step the latest row of rows that names token runs
// (record.PhaseRow.StepTask), by the moment its entry was raised and then by its entry: "" where no
// row names token, and where the latest one names no step, as a row raised before the plan does.
func latestStepTask(rows []record.PhaseRow, token claim.Token) string {
	var latest *record.PhaseRow
	for at := range rows {
		row := &rows[at]
		if row.Claim == token && (latest == nil || row.EntryRaisedAt.After(latest.EntryRaisedAt) ||
			row.EntryRaisedAt.Equal(latest.EntryRaisedAt) && row.Entry > latest.Entry) {
			latest = row
		}
	}
	if latest == nil {
		return ""
	}
	return latest.StepTask
}

// standingOfTask is where issue stands for task alone, which stands at act (nil for a task at no
// act), as the workflow reads a copy of the issue for one task: at the phase of its act, held from
// it for a held or a stopped task (record.TaskStanding), and held with the issue's own hold for a
// running task whose issue is held from that phase, a hold the release before wrote on the issue
// alone. A task at no act, a done one and one that left stand where the issue stands: the phase of
// a run off every act of its tasks (planning, admitted, awaiting_person, done) is the issue's, and
// so is the phase of the issue whose plan holds that task alone.
func standingOfTask(issue record.Issue, task record.PlanTask, act *record.RunningStep) (phase.Phase, *record.Hold) {
	switch {
	case act == nil || task.State == record.TaskDone || task.State == record.TaskLeft:
		return issue.Phase, issue.Hold
	case task.State == record.TaskRunning && issue.Hold != nil && issue.Hold.From == act.Phase:
		return issue.Phase, issue.Hold
	}
	return record.TaskStanding(act.Phase, task.State, task.HoldReason)
}
