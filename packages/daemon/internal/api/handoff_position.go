package api

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// completionPosition is where issue key stands as the completion route reads it, in one repeatable-read
// snapshot: the issue record, the root's tree run (record.Issue.TreeRun, not necessarily the
// root's current issue generation), whether the tree lingers, and the
// task of its plan whose step completes (completingTask; the zero TaskID for an issue with no plan
// rows at its generation, which walks today's line), its pass — that task's count of returns to an earlier
// step, which an issue with no plan rows keeps on its implementer's phases row
// (record.ImplementerCounts), which tells each implementing, testing, and reviewing pass from the
// last — the place the task stands at (record.PlanTask.Place) and the task's steps, the issue's
// phases rows, its pull request record, nil while none is recorded — the completion route judges
// the head a completion names against it, and the owed route reads it in merging, where a merged
// pull request is what finishes the phase (record.MergedInMerging), and for the merge forward that
// holds the asking role (record.MergeForwardHolds) — the production check at the requested opening,
// nil if no opening is requested or none is recorded there, and the newest open check read
// separately for refusal text. The snapshot also holds the newest run with a retro opened after
// the issue's close (record.RunRetro.AfterClose), open or ended, nil if none. Each route reads a
// role's row where the task stands (roleRow).
//
// Of a plan of any count of tasks, one among them, the position is the completing task's: task is
// its id, the pass is that task's, its place, its steps and whether it merges are that task's, the
// pull request is that task's own row among the issue's rows (record.Store.TaskPullRequestRows),
// which for the one task of a plan of one is the issue's merge pull request, and branch its branch
// (record.PlanTask.BranchOf), and taskState its state. Of a plan of several tasks, issue stands
// where the issue stands for that task alone (record.StandingOfTask); of a plan of one task, issue
// is the issue itself, as before tasks. recorded is the issue itself whatever its plan, the record
// a refusal about the issue reads (the done issue's, CHECK_LOOK_NOT_SERVED). noStep says the
// completion is of no task of the plan, and of no phase of it. Of an issue with no plan rows, task
// is the zero TaskID, taskState is "", branch and pullRequest are the issue's own, as before tasks.
type completionPosition struct {
	issue           *record.Issue
	recorded        *record.Issue
	taskState       record.TaskState
	treeGeneration  uint64
	lingers         bool
	task            record.TaskID
	noStep          bool
	branch          string
	pass            int
	at              record.TaskPlace
	steps           []record.PlanStep
	merges          bool
	rows            []record.PhaseRow
	pullRequest     *record.PullRequest
	check           *record.ProductionCheck
	newestOpenCheck *record.ProductionCheck
	retro           *record.RunRetro
}

// roleRow is role's row where the task stands (record.PhaseRowAt, on the task's place, its steps
// and the phase the issue stands in for that task, by the rule of record.RoleRowAt), and the role's
// one row of an issue with no plan rows (record.NoPlanRowsRowOf). A claim whose work names no task
// of the plan (noStep) reads the role's latest row (record.RowNamingNoTask), which the owed route
// reads and the completion route never reaches, since it refuses such a completion. The routes
// read from it the phase entry the role's current phase is on (record.PhaseRow.Entry, 0 on a row
// no start has stamped) and whether the start that raised it moved the issue back
// (record.PhaseRow.EntryMovedBack), whether the row records its completion of that phase
// (record.PhaseRow.Completed, which the owed route reads and the completion route does not), and,
// of the implementer's row, the handoff record it last named for a file-backed phase
// (record.PhaseRow.LastHandoff). p holds an issue.
func (p completionPosition) roleRow(role claim.Role) record.PhaseRow {
	switch {
	case p.task != (record.TaskID{}):
		return record.PhaseRowAt(p.rows, role, p.task, p.at, p.steps, p.merges, record.StandsAt(*p.issue))
	case p.noStep:
		return record.RowNamingNoTask(p.rows, role)
	}
	return record.NoPlanRowsRowOf(p.rows, role)
}

// handoffPosition reads the task of the step claim c's completion is of (completingTask), from c
// as its caller read it once, and, if named, the production check opened at checkOpenedAt. An
// unrecorded issue is a position with no issue and no error.
func (s *server) handoffPosition(ctx context.Context, key string, c supervise.Claim, checkOpenedAt *time.Time) (completionPosition, error) {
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
		stored, err := s.records.Plan(ctx, tx, key, issue.Generation)
		if err != nil {
			return err
		}
		pos := completionPosition{issue: issue, recorded: issue, treeGeneration: root.TreeRun(), lingers: root.Lingers(), branch: claim.IssueBranch(key), rows: rows}
		counts := record.ImplementerCounts(rows)
		if stored != nil {
			task, ok := completingTask(*issue, stored, rows, c)
			if !ok {
				pos.noStep = true
			} else {
				merging, merges := stored.MergingTask()
				pos.task, pos.taskState, pos.branch, counts = task.TaskID(), task.State, task.BranchOf(key), task.Counts
				pos.at, pos.steps, pos.merges = task.Place, stored.Steps[task.Task], merges && task.TaskID() == merging
				// A completion of a plan of several tasks is keyed and judged where its task
				// stands, by the rule the workflow reads its copy of the issue for that task with
				// (workflow's scopeStanding, over record.StandingOfTask), on the line that task
				// walks, read from the plan as the workflow reads it (walkOfTask): a task whose
				// agent runs no step, a late report, a step that waits or a stopped task among
				// them, stands where its own place puts it. The merger's owed completion in
				// verifying reaches the workflow rather than being refused as a finished task's
				// in two ways. Where the completing task is the plan's one task that merges, the
				// one no task needs (pos.merges, record.StoredPlan.MergingTask), the case of
				// record.StandingOfTask for the done task whose merge its issue verifies stands it
				// in verifying. And whatever the plan, the task whose own pull request is the
				// issue's merge (record.Issue.Merge) is read as the issue itself once that pull
				// request is read (below, while the record still owes the merger's completion):
				// each other task that merges needs it, since pos.merges is false for such a task
				// and its line read here holds no merge. An issue whose plan holds one task is
				// keyed and judged where the issue itself stands, wherever its task stands.
				if len(stored.Tasks) > 1 {
					standing := *issue
					standing.Phase, standing.Hold = record.StandingOfTask(*issue, stored, task, record.Line(stored.Steps[task.Task], pos.merges))
					pos.issue = &standing
				}
			}
		}
		pos.pass = counts.Pass
		if !pos.noStep {
			prs, err := s.records.TaskPullRequestRows(ctx, tx, key)
			if err != nil {
				return err
			}
			if at := slices.IndexFunc(prs, func(pr record.PullRequest) bool {
				if stored == nil {
					return pr.Branch == claim.IssueBranch(key)
				}
				return pr.Task == pos.task.String()
			}); at >= 0 {
				pr := prs[at]
				pos.pullRequest = &pr
				if issue.Phase == phase.Verifying && issue.MergerCompletionOwed && record.IssueMerged(&pr) && pr.Number == issue.Merge.Number {
					pos.issue, pos.merges = issue, true
				}
			}
		}
		if checkOpenedAt != nil {
			if pos.check, err = s.records.ProductionCheckAt(ctx, tx, key, *checkOpenedAt); err != nil {
				return err
			}
		}
		if checkOpenedAt == nil && issue.Phase == phase.Done ||
			checkOpenedAt != nil && (pos.check == nil || !pos.check.Open() || !pos.check.OpenedAt.Equal(*checkOpenedAt)) {
			if pos.newestOpenCheck, err = s.records.NewestOpenProductionCheck(ctx, tx, key); err != nil {
				return err
			}
		}
		if pos.retro, err = s.records.NewestRetroAfterClose(ctx, tx, key); err != nil {
			return err
		}
		position = pos
		return nil
	})
	return position, err
}

// completingTask is the task of stored, the plan of issue's run, whose step a completion from claim
// c completes: the task record.CompletionTaskOf names from the work the completion is of
// (completingWork) and rows, the issue's phases rows, the one rule the workflow's handoff reads too
// (workflow's completionScope): the task record.ClaimTaskOf names, else, for the role's own claim,
// the plan's one task, else the task that merges where the plan holds at most one merge, whose work
// a row raised before the plan is of. ok is false where none of these is a task of stored: the
// completion is of no step of the plan, a keyed agent's claim that names no task and whose agent
// runs no step among them. Each role of an issue works on one claim, which two tasks' steps of that
// role share, so neither the claim's token nor its agent's name says which step completes.
func completingTask(issue record.Issue, stored *record.StoredPlan, rows []record.PhaseRow, c supervise.Claim) (record.PlanTask, bool) {
	task, named := record.CompletionTaskOf(issue, stored, rows, completingWork(c))
	if !named {
		return record.PlanTask{}, false
	}
	return stored.TaskOf(task)
}

// completingWork is what names the work a turn of claim c completes (record.ClaimWork): its role
// and token, the phase entry it serves (supervise.Claim.ServingEntry), which its completion carries
// (intake.HandoffComplete.Entry), and the plan task of the task it holds (supervise.Delivery.PlanTask)
// where that task is of that entry, or where c serves no entry, so that the task it holds is the
// only work it can be on. A task of a later entry, queued in place of the task the turn took
// (supervise's queue), is the work of the claim's next turn, and names nothing of this one's.
func completingWork(c supervise.Claim) record.ClaimWork {
	work := record.ClaimWork{Role: c.Role, Token: c.Token, Entry: c.ServingEntry()}
	if p := c.Pending; p != nil && (work.Entry == 0 || p.Entry == work.Entry) {
		work.Task = p.PlanTask
	}
	return work
}
