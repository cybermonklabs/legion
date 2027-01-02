package api

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	coreworkflow "github.com/cybermonklabs/legion/packages/daemon/internal/core/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/corerun/workflowcore"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

type completionPosition struct {
	issue           *record.Issue
	phase           phase.Phase
	ownPhase        phase.Phase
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
	workerRole      claim.Role
	pass            int
	at              record.TaskPlace
	steps           []record.PlanStep
	merges          bool
	rows            []record.PhaseRow
	pullRequest     *record.PullRequest
	entries         []record.Run
	check           *record.ProductionCheck
	newestOpenCheck *record.ProductionCheck
	stepClaim       claim.Token
	retro           *record.RunRetro
	plan            *record.StoredPlan
	refused         []workflowcore.RefusedStart
}

func (p completionPosition) roleRow(role claim.Role) record.PhaseRow {
	return record.PhaseRowAt(p.rows, role, p.task, p.at, p.steps, p.merges, p.standsAt())
}

func (p completionPosition) standsAt() phase.Phase {
	return record.StandsAtOf(p.phase, p.hold)
}

func (p completionPosition) stepRole(role claim.Role) claim.Role {
	if p.workerRole != "" {
		return p.workerRole
	}
	return role
}

func (p completionPosition) runPlace(role claim.Role) (record.StepPlace, bool) {
	return record.RunPlaceAt(role, p.task, p.at, p.steps, p.merges, p.standsAt())
}

func (p completionPosition) stands(role claim.Role, entry int64) bool {
	place, ok := p.runPlace(role)
	at := place.TaskPlace()
	var superseding int64
	for _, r := range p.refused {
		if ok && r.Task == p.task && r.Place == at && r.Role == role {
			superseding = max(superseding, r.Entry)
		}
	}
	if p.task == "" || !p.ran || p.completion != p.phase || p.at.Kind != record.PlaceStep {
		return !coreworkflow.Superseded(superseding, entry)
	}
	runs := ok && slices.ContainsFunc(p.issue.Running, func(step record.RunningStep) bool {
		return step.Task == p.task && step.Role == role && step.At == at
	})
	run := p.run.Ref.Place()
	task := coreworkflow.Task{ID: p.task, At: int64(p.at.Position)}
	return coreworkflow.StepStands(coreworkflow.ReportPlace{Task: task, Place: int64(place.Place), RunsStep: runs,
		Own: p.run.Role == role, RunTask: run.Task, RunPlace: int64(run.Place)}, superseding, entry)
}

func (p completionPosition) roleEntry(role claim.Role) record.Run {
	if role == claim.RoleArchitect {
		architect := record.ArchitectRow(p.rows)
		return record.Run{Role: role, Entry: record.RunEntry{Entry: architect.Entry, Task: architect.EntryTask}}
	}
	place, placed := p.runPlace(role)
	return record.EntryRunAt(p.entries, p.issue.Key, p.issue.Generation, role, place, placed)
}

func (p completionPosition) stepWorker(project string, role claim.Role) (claim.Token, error) {
	return record.EntryWorker(project, p.issue.Key, p.issue.Generation, role, p.roleEntry(role), func() (record.PlanStep, bool) {
		if place, placed := p.runPlace(role); placed {
			return record.StepOfPlace(p.steps, place.TaskPlace())
		}
		return record.PlanStep{}, false
	})
}

func (s *server) handoffPosition(ctx context.Context, key string, role claim.Role, completing claim.Token, checkOpenedAt *time.Time,
	claimSnapshot *supervise.Claim, owes bool) (completionPosition, error) {
	return s.completionLocation().handoffPosition(ctx, key, role, completing, checkOpenedAt, claimSnapshot, owes)
}

func (s completionLocation) handoffPosition(ctx context.Context, key string, role claim.Role, completing claim.Token, checkOpenedAt *time.Time,
	claimSnapshot *supervise.Claim, owes bool) (completionPosition, error) {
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
		var served *supervise.Claim
		if claimSnapshot != nil && checkOpenedAt == nil {
			if *claimSnapshot, err = store.ClaimTx(ctx, tx, completing); err != nil {
				return err
			}
			served = claimSnapshot
		}
		pos, err := s.completionStanding(ctx, tx, issue, completing, served)
		if err != nil {
			return err
		}
		pos.treeGeneration, pos.lingers = root.TreeRun(), root.Lingers()
		if pos.entries, err = s.records.EntryRuns(ctx, tx, []string{key}); err != nil {
			return err
		}
		if !pos.noStep {
			switch {
			case pos.run.Ref.Kind() != "":
				pos.pullRequest, err = s.records.PullRequestRowOfRun(ctx, tx, pos.run.Ref)
			case pos.taskID.String() != "":
				pos.pullRequest, err = s.records.PullRequestRowOfTask(ctx, tx, pos.taskID)
			case pos.plan == nil:
				pos.pullRequest, err = s.records.MergePullRequestRow(ctx, tx, key)
			}
			if err != nil {
				return err
			}
			if pr := pos.pullRequest; pr != nil && record.LeftBehind(issue, pr, s.renames.Same) {
				pos.pullRequest = nil
			}
			if pos.phase == phase.Done && pos.taskState == record.TaskDone && pos.merges &&
				pos.at.Kind == record.PlaceMerge && pos.run.Ref.Place() == pos.at.StepPlace(pos.task) &&
				pos.run.Role == claim.RoleMerger && record.IssueMerged(pos.pullRequest) && pos.pullRequest.MergedAsOwn {
				if _, given := pos.run.GivenFor(issue.Generation); given {
					pos.phase, pos.hold = phase.Verifying, nil
				}
			}
		}
		if owes && !pos.noStep && pos.task != "" {
			if pos.refused, err = workflowcore.RefusedStarts(ctx, tx, s.records, *issue); err != nil {
				return err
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
			if pos.stepClaim, err = pos.stepWorker(s.project, role); err != nil {
				return err
			}
		}
		position = pos
		return nil
	})
	return position, err
}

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

func (s *server) completionStanding(ctx context.Context, tx pgx.Tx, issue *record.Issue, completing claim.Token, served *supervise.Claim) (completionPosition, error) {
	return s.completionLocation().completionStanding(ctx, tx, issue, completing, served)
}

func (s completionLocation) completionStanding(ctx context.Context, tx pgx.Tx, issue *record.Issue, completing claim.Token, served *supervise.Claim) (completionPosition, error) {
	key := issue.Key
	rows, err := s.records.Phases(ctx, tx, key)
	if err != nil {
		return completionPosition{}, err
	}
	stored, err := s.records.Plan(ctx, tx, key, issue.Generation)
	if err != nil {
		return completionPosition{}, err
	}
	run, ran, err := s.records.RunOfClaim(ctx, tx, key, issue.Generation, completing)
	if err != nil {
		return completionPosition{}, err
	}
	pos := standingOfRun(issue, rows, stored, run, ran)
	ownPhase := pos.phase
	if served != nil && ran {
		entryRun, found, err := s.runOfServedEntry(ctx, tx, pos, *served, completing)
		if err != nil {
			return completionPosition{}, err
		}
		if found {
			pos = standingOfRun(issue, rows, stored, entryRun, true)
		}
	}
	pos.ownPhase = ownPhase
	if pos.retro, err = s.completionRetro(ctx, tx, *issue, served, pos.run); err != nil {
		return completionPosition{}, err
	}
	return pos, nil
}

func (s completionLocation) completionRetro(ctx context.Context, tx pgx.Tx, issue record.Issue, served *supervise.Claim, step record.Run) (*record.RunRetro, error) {
	if served == nil {
		return nil, nil
	}
	retroRun := uint64(served.ServingRetro())
	generation := retroRun
	if generation == 0 {
		generation = issue.Generation
	}
	task := ""
	if pending := served.Pending; pending != nil && retroRun != 0 && uint64(pending.RetroRun) == retroRun &&
		(!pending.ConfirmedAt.IsZero() || served.ServingRetroRun == 0) {
		task = pending.PlanTask
	}
	if task == "" && step.Ref.Kind() == record.PlaceRetro && step.Ref.Generation() == generation &&
		step.Entry.Entry > 0 && step.Entry.Entry == served.ServingEntry(step.Role) {
		task = step.Ref.Task().String()
	}
	if task == "" && retroRun != 0 {
		if role := served.Role; served.ServingEntry(role) > 0 && served.ServingRun() == generation {
			run, found, err := s.records.RunOfEntry(ctx, tx, issue.Key, generation, served.Token, role, served.ServingEntry(role))
			if err != nil {
				return nil, err
			}
			if found && run.Ref.Kind() == record.PlaceRetro {
				task = run.Ref.Task().String()
			}
		}
	}
	if task != "" {
		retro, err := s.records.RetroOfTask(ctx, tx, record.TaskRetroKey{Issue: issue.Key, Generation: generation, Task: task})
		if err != nil || retro != nil {
			return retro, err
		}
		return s.records.RetroOfTask(ctx, tx, record.TaskRetroKey{Issue: issue.Key, Generation: generation})
	}
	retro, err := s.records.RetroOfAgent(ctx, tx, issue.Key, generation, served.Token)
	if err != nil || retro != nil {
		return retro, err
	}
	return s.records.RetroOfTask(ctx, tx, record.TaskRetroKey{Issue: issue.Key, Generation: generation})
}

func standingOfRun(issue *record.Issue, rows []record.PhaseRow, stored *record.StoredPlan, run record.Run, ran bool) completionPosition {
	pos := completionPosition{issue: issue, phase: issue.Phase, hold: issue.Hold, branch: claim.IssueBranch(issue.Key), rows: rows, run: run,
		workerRole: run.Role, plan: stored}
	counts := record.ImplementerCounts(rows)
	if stored != nil {
		if task, ok := completingTask(stored, run, ran); !ok {
			pos.noStep = true
		} else {
			pos.task, pos.taskID, pos.taskState, pos.branch, counts = task.Task, task.ID, task.State, task.BranchOf(issue.Key), task.Counts
			pos.at, pos.steps, pos.merges = task.Place, stored.Steps[task.Task], stored.TaskMerges(task.Task)
			pos.phase, pos.hold = record.StandingOfTask(*issue, task, record.Line(stored.Steps[task.Task], pos.merges))
		}
	}
	pos.pass = counts.Pass
	if !pos.noStep {
		pos.completion, pos.ran = run.Phase()
	}
	return pos
}

func (s completionLocation) runOfServedEntry(ctx context.Context, tx pgx.Tx, pos completionPosition, c supervise.Claim, token claim.Token) (record.Run, bool, error) {
	role := pos.stepRole(c.Role)
	serving, entry, _ := pos.claimServes(c, role, 0)
	if serving != pos.issue.Generation || entry <= 0 {
		return record.Run{}, false, nil
	}
	run, found, err := s.records.RunOfEntry(ctx, tx, pos.issue.Key, pos.issue.Generation, token, role, entry)
	if err != nil || !found || run.Ref.Place() == pos.run.Ref.Place() {
		return record.Run{}, false, err
	}
	return run, true, nil
}

func (p completionPosition) runStep() int {
	if run := p.run.Ref.Place(); run.Task == p.task && run.Kind == record.PlaceStep {
		return run.Place
	}
	return 0
}

func completingTask(stored *record.StoredPlan, run record.Run, ran bool) (record.PlanTask, bool) {
	id := run.Ref.Task().String()
	if !ran {
		id = onePlannedMerge(stored)
	}
	return stored.TaskOf(id)
}

func onePlannedMerge(stored *record.StoredPlan) string {
	if merging := stored.MergingTasks(); len(merging) == 1 {
		return merging[0]
	}
	return ""
}

func worksLinks(position completionPosition) bool {
	if position.plan == nil {
		return true
	}
	return position.task != "" && position.task == onePlannedMerge(position.plan)
}
