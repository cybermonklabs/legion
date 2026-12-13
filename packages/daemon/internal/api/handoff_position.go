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
// snapshot: the issue record, its tree's generation (the root's) and whether the tree lingers, the
// task of its plan whose step completes (completingTask; "" for an issue with no plan rows at its
// generation, which walks today's line), its pass — that task's count of returns to an earlier
// step, which an issue with no plan rows keeps on its implementer's phases row
// (record.ImplementerCounts), which tells each implementing, testing, and reviewing pass from the
// last — the place the task stands at (record.PlanTask.Place) and the task's steps, the issue's
// phases rows, its pull request record, nil while none is recorded — the completion route judges
// the head a completion names against it, and the owed route reads it in merging, where a merged
// pull request is what finishes the phase (record.MergedInMerging), and for the merge forward that
// holds the asking role (record.MergeForwardHolds) — the issue's open runs where that merge forward
// is owed, which name the worker it holds (record.MergeForwardWorker), the issue's entry runs, whose
// starts raised the entry each role stands on (record.Store.EntryRuns), the production check at the
// requested opening, nil if no opening is requested or none is recorded there, and, where an
// opening is requested or the issue is done, the newest open check, which only a refusal's text
// reads (checkReport, doneNotServed). The snapshot also holds the newest run with a retro opened
// after the issue's close (record.RunRetro.AfterClose), open or ended, nil if none. The owed route
// reads a role's row where the task stands from these (roleRow), and the run of the role's entry
// there (roleEntry), and holds the asking claim to stepClaim: the claim of the agent that works
// the role's step where the task stands (stepWorker), "" for a row that runs no step. The completion
// route instead holds a completion to the worker of the run it reports (reported), as the workflow's
// HANDOFF_NOT_THE_STEPS_WORKER fence does. Where that route asks whether the completing agent
// named its record before (asksPriorHandoff), and a row of its role holds what the completion
// reports, the snapshot also holds the issue's latest runs (rowRuns, record.Store.Runs), which
// say whose run each row is (record.PriorHandoff); rowRuns is nil otherwise.
//
// Of a plan of any count of tasks, one among them, the position is the completing task's: task is
// its id, the pass is that task's, its place, its steps and whether it merges are that task's, the
// pull request is the row on the completing run's branch, or its task's before a run starts,
// which for the one task of a plan of one is the issue's merge pull request, and branch its branch
// (record.PlanTask.BranchOf), and taskState its state. phase and hold are where the completing
// task stands alone (record.StandingOfTask), whatever the plan's count of tasks; of an issue with
// no plan rows, and of a completion of no task of the plan (noStep), the issue's own phase and hold
// as its record holds them, as before tasks. issue is the issue's own record whatever its plan,
// which carries no task's standing: a refusal about the issue reads it (the done issue's,
// CHECK_LOOK_NOT_SERVED), and every reading of where the completion stands reads phase and hold.
// noStep says the completion is of no task of the plan, and of no phase of it. Of an issue with no
// plan rows, task and taskState are "", branch the issue's own and the pull request the issue's
// own row, as before tasks.
//
// completion is the phase of the run the claim completing runs, or last ran, at the issue's
// generation (record.Run.Phase), and ran whether that claim runs or ran one there at all: the
// phase a completion is of (selectCompletion). run is that run, the zero run where the claim runs
// none, and taskID the stored identity of the completing task, "" of an issue with no plan rows:
// the pull request is read by them (handoffPosition). workerRole is the role of that run, "" where
// the claim runs none (stepRole), and plan the issue's stored plan at its generation, nil where it
// has none.
// base is the required non-default branch of the task's pull request (StoredPlan.BaseOf).
// Tasks with no joined inputs retain their existing stacked-branch behavior.
type completionPosition struct {
	issue           *record.Issue
	phase           phase.Phase
	hold            *record.Hold
	completion      phase.Phase
	ran             bool
	run             record.Run
	taskID          record.TaskID
	taskState       record.TaskState
	treeGeneration  uint64
	lingers         bool
	task            string
	noStep          bool
	branch          string
	base            string
	workerRole      claim.Role
	pass            int
	at              record.TaskPlace
	steps           []record.PlanStep
	merges          bool
	rows            []record.PhaseRow
	pullRequest     *record.PullRequest
	runs            []record.Run
	entries         []record.Run
	rowRuns         []record.Run
	check           *record.ProductionCheck
	newestOpenCheck *record.ProductionCheck
	stepClaim       claim.Token
	retro           *record.RunRetro
	plan            *record.StoredPlan
}

// roleRow is role's row where the task stands (record.PhaseRowAt, on the task's place, its steps
// and the phase the completing task stands in, by the rule of record.RoleRowAt). The owed route
// reads from it whether the row records its completion of that phase (record.PhaseRow.Completed),
// and the completion route reads it as the row of a completion of the phase the task stands in
// (completionPosition.reported) and for a merger's completion it attributes to no run
// (recordedMergerCompletion). p holds an issue.
func (p completionPosition) roleRow(role claim.Role) record.PhaseRow {
	return record.PhaseRowAt(p.rows, role, p.task, p.at, p.steps, p.merges, p.standsAt())
}

// standsAt is the phase the completing task stands at as the rules of a role's row and run read it
// (record.StandsAtOf over phase and hold).
func (p completionPosition) standsAt() phase.Phase {
	return record.StandsAtOf(p.phase, p.hold)
}

// stepRole is the immutable role of the completing claim's stored run. A claim that has not
// worked a run retains its own role, as the architect does at sign-off.
func (p completionPosition) stepRole(role claim.Role) claim.Role {
	if p.workerRole != "" {
		return p.workerRole
	}
	return role
}

// runPlace is the place of role's run where the task stands (record.RunPlaceAt, by the rule of
// roleRow), and whether the task gives role one.
func (p completionPosition) runPlace(role claim.Role) (record.StepPlace, bool) {
	return record.RunPlaceAt(role, p.task, p.at, p.steps, p.merges, p.standsAt())
}

// roleEntry is the run whose start raised the entry role stands on where the task stands: the run
// of the place of role's row there (runPlace), among the issue's entry runs (record.EntryRunAt),
// and for an issue with no plan rows and a role the task gives no place the role's run of its
// highest entry. The routes read from it the phase entry the role's current phase is on
// (record.RunEntry.Entry, 0 for a role that stands on none) and whether the
// start that raised it moved the issue back (record.RunEntry.MovedBack). A phase worker's entry is
// its run's, as the workflow reads it (entryRunIn). The architect runs no step, and its entry is
// its own phases row's (record.ArchitectRow), as the workflow's raise writes it. p holds an issue.
func (p completionPosition) roleEntry(role claim.Role) record.Run {
	if role == claim.RoleArchitect {
		architect := record.ArchitectRow(p.rows)
		return record.Run{Role: role, Entry: record.RunEntry{Entry: architect.Entry, Task: architect.EntryTask}}
	}
	place, placed := p.runPlace(role)
	return record.EntryRunAt(p.entries, p.issue.Key, p.issue.Generation, role, place, placed)
}

// reportedRun is the run a completion reports, as the completion route reads it (reported): its
// phases row, the run of the entry that row's step stands on, which the entry fence reads, and the
// place of its step where the task names the role at two steps, which the completion's key names.
type reportedRun struct {
	row   record.PhaseRow
	entry record.Run
	place int
}

// reported is the run that role's completion serving entry reports (reportedRun). Where the claim's
// run is of the phase the task stands in, or the claim runs none, it is the role's row where the
// task stands (roleRow) and the run of the role's entry there (roleEntry), as before. Where the
// claim's run is of a phase the task has left, it is the row of the run whose start raised entry,
// among the task's runs alone (record.CompletionRow), and the run of the entry that row's step
// stands on (record.RowRun), so a role at two steps is held to the step whose run it reports, as
// the workflow holds it (workflow's handoff). The place is the step of that row (record.RunPlace)
// where the task's steps name role at two places or more (record.StandsTwice), and 0 otherwise.
// p holds an issue.
func (p completionPosition) reported(role claim.Role, entry int64) reportedRun {
	run := reportedRun{row: p.roleRow(role), entry: p.roleEntry(role)}
	if role != claim.RoleArchitect && p.ran && p.completion != p.phase {
		run.row = record.CompletionRow(p.rows, p.entries, p.issue.Key, p.issue.Generation, role, entry, p.task)
		run.entry = record.RowRun(p.entries, p.issue.Key, p.issue.Generation, run.row)
	}
	if record.StandsTwice(role, p.steps) {
		run.place = record.RunPlace(run.row, p.at, p.steps, p.merges)
	}
	return run
}

// asksPriorHandoff says whether the completion route asks, before it records role's completion,
// whether the completing agent named its record before (record.PriorHandoff, the workflow's
// HANDOFF_NOT_NEW): only of the implementer's completion while the task stands in implementing on
// a tree that does not linger, whose read of GitHub that answer spares
// (implementationPullRequest).
func (p completionPosition) asksPriorHandoff(role claim.Role) bool {
	return role == claim.RoleImplementer && p.phase == phase.Implementing && !p.lingers
}

// stepWorker is the claim of the agent that works the step whose run raised entry, in project:
// the run of role's reported step (reported) or of its step where the task stands (roleEntry). It is
// entry's claim where entry is of the issue's generation and names a claim of project
// (record.Run.ClaimOf), as the workflow's fence reads it (entryWorker); and for a step no run of
// which has started at this generation, the claim its start will run it on
// (record.StepRunClaim), at role's own place where the task stands (runPlace). An earlier
// generation's entry supplies the number to raise, not the claim. So a step's worker is the same
// claim before its run starts and after. p holds an issue.
func (p completionPosition) stepWorker(project string, role claim.Role, entry record.Run) (claim.Token, error) {
	return record.EntryWorker(project, p.issue.Key, p.issue.Generation, role, entry, func() (record.PlanStep, bool) {
		if place, placed := p.runPlace(role); placed {
			return record.StepOfPlace(p.steps, place.TaskPlace())
		}
		return record.PlanStep{}, false
	})
}

// handoffPosition reads key's position (completionPosition) for the claim completing, the claim of
// role that completes or that asks what it owes, and, where one is named, the production check
// opened at checkOpenedAt; an issue the workflow does not record is a position with no issue and
// no error. The pull request is the completing run's row, else the task's, else the issue's merge
// row: each route reads its head and state and writes nothing of it. reported is each text, as the
// store keeps it, that the completion may report as its own (answerCompletion's reported: its
// handoff record or its commit), and nil for the owed route, which reports nothing: the issue's
// latest runs are read only where the route asks whose row holds one of them (asksPriorHandoff,
// record.HoldsHandoff). Where claimSnapshot is non-nil and no check is named, it also reads the
// stored claim of completing into claimSnapshot through the same transaction, so the claim and the
// issue it completes are read at one moment.
func (s *server) handoffPosition(ctx context.Context, key string, role claim.Role, completing claim.Token, checkOpenedAt *time.Time, reported []string, claimSnapshot *supervise.Claim) (completionPosition, error) {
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
		pos, err := s.completionStanding(ctx, tx, issue, completing)
		if err != nil {
			return err
		}
		pos.treeGeneration, pos.lingers = root.TreeRun(), root.Lingers()
		if pos.entries, err = s.records.EntryRuns(ctx, tx, []string{key}); err != nil {
			return err
		}
		// The base of the completing task's pull request, where it is a need's branch or its join
		// branch rather than the issue's default branch (record.StoredPlan.BaseOf): the
		// implementer's completion is held to a pull request against it (implementationPullRequest).
		if pos.plan != nil && !pos.noStep {
			base, err := pos.plan.BaseOf(*issue, pos.task)
			if err != nil {
				return err
			}
			if base != issue.DefaultBranch {
				pos.base = base
			}
		}
		if !pos.noStep {
			switch {
			case pos.run.Ref.Kind() != "":
				pos.pullRequest, err = s.records.PullRequestRowOfRun(ctx, tx, pos.run.Ref)
			case pos.taskID.String() != "":
				pos.pullRequest, err = s.records.PullRequestRowOfTask(ctx, tx, pos.taskID)
			default:
				pos.pullRequest, err = s.records.MergePullRequestRow(ctx, tx, key)
			}
			if err != nil {
				return err
			}
			if pr := pos.pullRequest; pr != nil {
				// The task's worker is needed to judge an ask made at its implementation step.
				if _, open := record.OpenMergeForward(*pr); open {
					if pos.runs, err = s.records.OpenRuns(ctx, tx, []string{key}); err != nil {
						return err
					}
				}
			}
			// A record no row of the role holds is new whoever ran the row, so the runs that
			// say whose row holds one are read only where a row of the role holds what the
			// completion reports, and only for a completion the route asks it of. The role is
			// the one the claim's run works (stepRole), as the route reads it.
			stepRole := pos.stepRole(role)
			if pos.asksPriorHandoff(stepRole) && slices.ContainsFunc(reported, func(text string) bool { return record.HoldsHandoff(pos.rows, stepRole, text) }) {
				if pos.rowRuns, err = s.records.Runs(ctx, tx, []string{key}); err != nil {
					return err
				}
			}
		}
		if checkOpenedAt != nil {
			if pos.check, err = s.records.ProductionCheckAt(ctx, tx, key, *checkOpenedAt); err != nil {
				return err
			}
		}
		if checkOpenedAt != nil || issue.Phase == phase.Done {
			if pos.newestOpenCheck, err = s.records.NewestOpenProductionCheck(ctx, tx, key); err != nil {
				return err
			}
		}
		role = pos.stepRole(role)
		if pos.roleRow(role).StepTask != "" {
			if pos.stepClaim, err = pos.stepWorker(s.project, role, pos.roleEntry(role)); err != nil {
				return err
			}
		}
		if claimSnapshot != nil && checkOpenedAt == nil {
			if *claimSnapshot, err = store.ClaimTx(ctx, tx, completing); err != nil {
				return err
			}
		}
		position = pos
		return nil
	})
	return position, err
}

// selectCompletion supplies the phase a completion is of and the run of any no-phase retro c
// serves, from position, the completion standing (completionStanding) of c, whose token is token,
// read in the snapshot c was read in. The phase is the phase of the stored run c runs, or last
// ran, at the issue's generation (completionPosition.completion, record.Run.Phase). An architect
// claim that runs no such run, the architect's at admitted among them, completes the phase its
// task stands in (completionPosition.phase): the one standing fallback. Any other claim that runs
// no run with a known phase, and a claim whose completion is of no task of the plan
// (completionPosition.noStep), gets "": no phase is guessed from its role, its task or the issue.
// The retro never overrides the phase. The run is exactly servedRetroRun's, whether or not a phase
// is selected: a retained marker can outlast a report, whereas its retained-entry fallback
// requires an open retro. These describe the call, not permission to complete. The completion
// route reads the stored claim of its grant, and the record the stored claim its caller names.
func selectCompletion(position completionPosition, c *supervise.Claim, token claim.Token) (phase.Phase, uint64) {
	var of phase.Phase
	switch {
	case position.noStep:
	case position.ran:
		of = position.completion
	case c.Role == claim.RoleArchitect:
		of = position.phase
	}
	return of, servedRetroRun(*c, token, position.retro)
}

// completionStanding is the position of a completion by the claim completing of issue, read
// through tx: issue's phases rows, the plan of its generation, the run completing runs, or last
// ran, at that generation (record.Store.RunOfClaim), and that run's role, the task of the plan
// that run is of (completingTask), where that task stands and the phase of that run
// (record.Run.Phase), and the newest retro after a close (record.Store.NewestRetroAfterClose). Its
// caller reads issue through the same tx. It is the one owner of the reads completion selection
// needs (selectCompletion), so the completion route (handoffPosition) and the claimed record
// (describeCompletion) each read them once, in their own snapshot, and select alike for the same
// stored state. It reads no tree root, entry run, pull request or check, and leaves the task's base
// to the completion route (handoffPosition).
func (s *server) completionStanding(ctx context.Context, tx pgx.Tx, issue *record.Issue, completing claim.Token) (completionPosition, error) {
	key := issue.Key
	rows, err := s.records.Phases(ctx, tx, key)
	if err != nil {
		return completionPosition{}, err
	}
	stored, err := s.records.Plan(ctx, tx, key, issue.Generation)
	if err != nil {
		return completionPosition{}, err
	}
	// The run the completing claim runs, or last ran, at the issue's generation: the task a
	// completion of a plan is of (completingTask) and the phase it completes.
	run, ran, err := s.records.RunOfClaim(ctx, tx, key, issue.Generation, completing)
	if err != nil {
		return completionPosition{}, err
	}
	pos := completionPosition{issue: issue, phase: issue.Phase, hold: issue.Hold, branch: claim.IssueBranch(key), rows: rows, run: run,
		workerRole: run.Role, plan: stored}
	counts := record.ImplementerCounts(rows)
	if stored != nil {
		if task, ok := completingTask(stored, run, ran); !ok {
			pos.noStep = true
		} else {
			merging, merges := stored.MergingTask()
			pos.task, pos.taskID, pos.taskState, pos.branch, counts = task.Task, task.ID, task.State, task.BranchOf(key), task.Counts
			pos.at, pos.steps, pos.merges = task.Place, stored.Steps[task.Task], merges && task.Task == merging
			// A completion is keyed and judged where its task stands, whatever the plan's
			// count of tasks, by the rule the workflow reads its task's standing with
			// (workflow's TaskScope.standing, over record.StandingOfTask), on the line that
			// task walks, read from the plan as the workflow reads it (walkOfTask): a task
			// whose agent runs no step, a late report, a step that waits or a stopped task
			// among them, stands where its own place puts it. The merger's owed completion in
			// verifying reaches the workflow rather than being refused as a finished task's,
			// by the case of record.StandingOfTask that holds it.
			pos.phase, pos.hold = record.StandingOfTask(*issue, task, record.Line(stored.Steps[task.Task], pos.merges))
		}
	}
	pos.pass = counts.Pass
	if !pos.noStep {
		// The phase of the run the completing claim runs or last ran, read in this snapshot
		// beside where its task stands: the phase its completion is of (selectCompletion).
		pos.completion, pos.ran = run.Phase()
	}
	if pos.retro, err = s.records.NewestRetroAfterClose(ctx, tx, key); err != nil {
		return completionPosition{}, err
	}
	return pos, nil
}

// completingTask is the task of stored whose step a completion is of. Where ran is true, it is the
// task of run, the run the caller read for the completing claim (record.Store.RunOfClaim): that
// claim's open run at the issue's generation, else its latest run there, which a completion reports
// that arrives after its run ended or its task was stopped. Where ran is false, it is the task that
// merges (record.StoredPlan.MergingTask). ok is false where that task is not a task of stored: the
// completion is of no step of the plan.
func completingTask(stored *record.StoredPlan, run record.Run, ran bool) (record.PlanTask, bool) {
	id := run.Ref.Task().String()
	if !ran {
		id, _ = stored.MergingTask()
	}
	return stored.TaskOf(id)
}
