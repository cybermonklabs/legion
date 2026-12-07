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
// step, which an issue with no plan rows keeps on its implementer's phases row
// (record.ImplementerCounts), which tells each implementing, testing, and reviewing pass from the
// last — the place the task stands at (record.PlanTask.Place) and the task's steps, the issue's
// phases rows, its pull request record, nil while none is recorded — the completion route judges
// the head a completion names against it, and the owed route reads it in merging, where a merged
// pull request is what finishes the phase (record.MergedInMerging), and for the merge forward that
// holds the asking role (record.MergeForwardHolds) — its production check, nil while none was ever
// opened, and the record of its newest run that holds a retro Legion opened after the issue's
// close (record.RunRetro.AfterClose), open or ended, nil while no close opened one. The owed route
// reads a role's row where the task stands from these (roleRow), and the completion route the row
// of the run a completion reports (run); each holds the asking claim to stepClaim as the
// completion route holds a completion to it (workflow's HANDOFF_NOT_THE_STEPS_WORKER): stepClaim
// is the claim of the agent that works the role's step while the role's row where the task stands
// runs a step of the plan (record.StepWorkerAt), "" for a row that runs no step.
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
// and taskState are "", branch the issue's own and the pull request the issue's own row, as before
// tasks.
//
// base is the branch the completing task's pull request must be against where that is a need's
// branch or the task's join branch (record.StoredPlan.BaseOf): the base of a task that needs other
// tasks, implements, and does not merge. It is "" for every other task, whose base is the
// repository's default branch, and for an issue with no plan rows: the one task of a plan of one,
// and a task that needs none, may open its pull request against the branch of another issue, as a
// stacked change does (the implementer's completion, implementationPullRequest, reads no base for
// them).
type completionPosition struct {
	issue          *record.Issue
	recorded       *record.Issue
	taskState      record.TaskState
	treeGeneration uint64
	lingers        bool
	task           string
	noStep         bool
	branch         string
	base           string
	pass           int
	at             record.TaskPlace
	steps          []record.PlanStep
	merges         bool
	rows           []record.PhaseRow
	pullRequest    *record.PullRequest
	check          *record.ProductionCheck
	stepClaim      claim.Token
	retro          *record.RunRetro
	// agentRole is the role of the running step the completing claim's agent works
	// (record.Issue.StepOfClaimAgent), "" where it works none or the issue has no plan rows (stepRole).
	agentRole claim.Role
}

// roleRow is role's row where the task stands (roleRowFound), from which the owed route reads the
// phase entry the role's current phase is on (record.PhaseRow.Entry, 0 on a row no start has
// stamped) and whether the row records its completion of that phase (record.PhaseRow.Completed).
// p holds an issue.
func (p completionPosition) roleRow(role claim.Role) record.PhaseRow {
	row, _, _ := p.roleRowFound(role)
	return row
}

// completingRun is the row of the run a completion reports (record.CompletionRow), the highest
// entry of another step or retro that row's worker ran (record.OtherStepsEntry), and the run's
// place where the task names the role at two steps (record.RunPlace).
type completingRun struct {
	row             record.PhaseRow
	otherStepsEntry int64
	place           int
}

// run is the run that role's completion serving entry reports (completingRun), which the
// completion route's entry fence and key read. The route reads from its row the phase entry the
// row stands on (record.PhaseRow.Entry) and whether the start that raised it moved the issue back
// (record.PhaseRow.EntryMovedBack); whether the record a completion names is new is read from
// every row of the completing claim and from when the row's entry was raised
// (record.HandoffNotNew). Its other steps' entry is 0 for a completion of no entry. p holds an
// issue.
func (p completionPosition) run(role claim.Role, entry int64) (completingRun, error) {
	row := record.CompletionRow(p.rows, *p.issue, role, entry, p.task, p.at, p.steps, p.merges)
	otherStepsEntry, err := record.OtherStepsEntry(p.rows, row, *p.issue, entry)
	if err != nil {
		return completingRun{}, err
	}
	run := completingRun{row: row, otherStepsEntry: otherStepsEntry}
	if record.StandsTwice(role, p.steps) {
		run.place = record.RunPlace(row, p.at, p.steps, p.merges)
	}
	return run, nil
}

// roleRowFound is role's row where the task stands, on the task's place, its steps and the phase
// the issue stands in for that task, with its place in the task and how it was found
// (record.RoleRowAt), by which stepClaim names the worker of the row's step (record.StepWorkerAt).
// p holds an issue.
func (p completionPosition) roleRowFound(role claim.Role) (record.PhaseRow, record.TaskPlace, record.RowFound) {
	return record.RoleRowAt(p.rows, role, p.task, p.at, p.steps, p.merges, record.StandsAt(*p.issue))
}

// stepRole is the role whose step a claim of role works where the position stands, as the
// completion route and the owed route read it: the role of the running step whose agent is that
// claim's (agentRole; a claim runs at most one step at a time), which is role itself for a claim of
// one role and the other role's for a keyed agent working a step of another role than the one its
// claim was made for, since its key names steps of both and it works them all in that one claim
// (record.PlaceClaim). Its completion is then judged on that step's row, by that role's fences and
// verdict rule, and the fact carries that role. Where the claim's agent runs no step, role itself,
// but for the issue's own architect while its task stands in a retro its owner does
// (record.StandsAt, held or not; record.OwnersRetro: the task has no step of the type
// implementation), whose role is the retro's (phase.RoleFor), the implementer: the owner's steps
// name no agent of the issue. That retro's entry raised the implementer's row of the task's retro
// and wrote the owner's claim on it (the workflow's enter), so the owner's completion is judged on
// that row, as the retro's, by the same fences as an implementer's, its claim held to the row's
// (intake.StepWorkerFence), and is recorded and moves the task as the retro's completion. Every
// other completion of the architect, its acceptance's and one at a retro its task's implementer
// does among them, keeps its role, which the workflow refuses (ACCEPTANCE_IS_SIGN_OFF). p holds an
// issue.
func (p completionPosition) stepRole(role claim.Role) claim.Role {
	if p.agentRole != "" {
		return p.agentRole
	}
	if role == claim.RoleArchitect && p.task != "" && record.StandsAt(*p.issue) == phase.Retro && record.OwnersRetro(p.steps) {
		return phase.RoleFor(phase.Retro)
	}
	return role
}

// handoffPosition reads key's position (completionPosition) for completing, the claim of role
// that completes or that asks what it owes. An issue the workflow does not record is a position
// with no issue and no error. The pull request is its row alone among the issue's task rows
// (record.Store.TaskPullRequestRows): each route reads its head and its state and writes nothing
// of it.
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
		stored, err := s.records.Plan(ctx, tx, key, issue.Generation)
		if err != nil {
			return err
		}
		pos := completionPosition{issue: issue, recorded: issue, treeGeneration: root.TreeRun(), lingers: root.Lingers(), branch: claim.IssueBranch(key),
			rows: rows}
		counts := record.ImplementerCounts(rows)
		if stored != nil {
			task, agentRole, ok := completingTask(*issue, stored, rows, completing)
			// The role of the step the completing claim's agent runs, which a keyed agent's claim
			// can run for a role other than the one it was made for (stepRole).
			pos.agentRole = agentRole
			if !ok {
				pos.noStep = true
			} else {
				merging, merges := stored.MergingTask()
				pos.task, pos.taskState, pos.branch, counts = task.Task, task.State, task.BranchOf(key), task.Counts
				pos.at, pos.steps, pos.merges = task.Place, stored.Steps[task.Task], merges && task.Task == merging
				base, err := stored.BaseOf(*issue, task.Task)
				if err != nil {
					return err
				}
				if base != issue.DefaultBranch {
					pos.base = base
				}
				// A completion of a plan of several tasks is keyed and judged where its task
				// stands, by the rule the workflow reads its copy of the issue for that task with
				// (workflow's scopeStanding, over record.StandingOfTask), on the line that task
				// walks, read from the plan as the workflow reads it (walkOfTask): a task whose
				// agent runs no step, a late report, a step that waits or a stopped task among
				// them, stands where its own place puts it. The merger's owed completion in
				// verifying reaches the workflow rather than being refused as a finished task's,
				// by the case of record.StandingOfTask that holds it. The copy's ViewTask keeps a
				// merge-forward hold on that task's worker, never a sibling's at the same phase.
				// An issue whose plan holds one task is keyed and judged where it stands itself,
				// as before tasks, wherever its task stands.
				if len(stored.Tasks) > 1 {
					standing := *issue
					standing.Phase, standing.Hold = record.StandingOfTask(*issue, stored, task, record.Line(stored.Steps[task.Task], pos.merges))
					standing.ViewTask = task.Task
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
		role = pos.stepRole(role)
		if row, place, found := pos.roleRowFound(role); row.StepTask != "" {
			if pos.stepClaim, err = record.StepWorkerAt(s.project, key, role, row, found, place, pos.steps, record.ClaimsByTask(stored)); err != nil {
				return err
			}
		}
		position = pos
		return nil
	})
	return position, err
}

// completingTask is the task of stored, the plan of issue's run, whose step the claim completing
// completes, and the role of that step where the claim's agent runs it (stepRole): the task of the
// running step the claim works (record.Issue.StepOfClaimAgent), with that step's role; for a claim
// that works none, the task of the step the latest phases row of rows that names the claim runs
// (record.LatestStepTask), which a completion reports that arrives after its step ended or its
// task was stopped, or before its start was delivered; and for a claim that no row names a step
// for, the task that merges (record.StoredPlan.MergingTask), whose work a row raised before the
// plan is of. The role is "" for both of the last two.
// ok is false where none of these is a task of stored: the completion is of no step of the plan.
func completingTask(issue record.Issue, stored *record.StoredPlan, rows []record.PhaseRow, completing claim.Token) (record.PlanTask, claim.Role, bool) {
	_, agent, _ := completing.Cut()
	if step, running := issue.StepOfClaimAgent(agent); running {
		task, ok := stored.TaskOf(step.Task)
		return task, step.Role, ok
	}
	id := record.LatestStepTask(rows, completing)
	if id == "" {
		id, _ = stored.MergingTask()
	}
	task, ok := stored.TaskOf(id)
	return task, "", ok
}
