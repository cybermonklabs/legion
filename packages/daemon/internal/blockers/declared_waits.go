package blockers

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func declaredWaits(ctx context.Context, tx pgx.Tx, store record.Store, project string, issues []record.Issue,
	started map[string]struct{},
) (map[string][]record.Run, error) {
	open, err := store.WaitingRuns(ctx, tx, project)
	if err != nil || len(open) == 0 {
		return nil, err
	}
	byKey := make(map[string]record.Issue, len(issues))
	for _, issue := range issues {
		byKey[issue.Key] = issue
	}
	waiting := make(map[string][]record.Run)
	for _, run := range open {
		key := run.Ref.Issue()
		issue, ours := byKey[key]
		_, begun := started[key]
		if !ours || !begun || run.Wait == nil {
			continue
		}
		cause, err := record.WaitEndCause(ctx, store, tx, issue, run)
		if err != nil {
			return nil, err
		}
		if cause == "" {
			waiting[key] = append(waiting[key], run)
		}
	}
	var parallel []string
	for key := range waiting {
		if len(otherSteps(byKey[key], waiting[key])) != 0 {
			parallel = append(parallel, key)
		}
	}
	if len(parallel) == 0 {
		return waiting, nil
	}
	slices.Sort(parallel)
	if err := removeWorkingIssues(ctx, tx, store, project, byKey, parallel, waiting); err != nil {
		return nil, err
	}
	return waiting, nil
}

func otherSteps(issue record.Issue, waiting []record.Run) []record.RunningStep {
	if issue.Hold != nil {
		return nil
	}
	var steps []record.RunningStep
	for _, step := range issue.Running {
		if step.Held {
			continue
		}
		if _, waits := record.RunOfStep(waiting, issue.Key, step); waits {
			continue
		}
		if slices.ContainsFunc(waiting, func(run record.Run) bool { return run.Ref.Task().String() != step.Task }) {
			steps = append(steps, step)
		}
	}
	return steps
}

type siblingWorker struct {
	issue record.Issue
	root  record.Issue
	step  record.RunningStep
	run   record.Run
}

func removeWorkingIssues(ctx context.Context, tx pgx.Tx, store record.Store, project string, issues map[string]record.Issue,
	parallel []string, waiting map[string][]record.Run,
) error {
	projectToken, err := claim.ProjectToken(project)
	if err != nil {
		return err
	}
	runs, err := store.Runs(ctx, tx, parallel)
	if err != nil {
		return err
	}
	var workers []siblingWorker
	var keys []record.RoleRunKey
	owners := make(map[string]claim.Token)
	var ownerTokens []claim.Token
	for _, key := range parallel {
		issue := issues[key]
		for _, step := range otherSteps(issue, waiting[key]) {
			if step.Role == claim.RoleArchitect {
				if _, found := owners[key]; !found {
					token, err := record.OwnerClaim(issue)
					if err != nil {
						return err
					}
					owners[key] = token
					ownerTokens = append(ownerTokens, token)
				}
				continue
			}
			run, found := record.RunOfStep(runs, key, step)
			if !found || run.Ref.Generation() != issue.Generation {
				delete(waiting, key)
				break
			}
			if run.Mark != record.RunOpen || run.Kept.Report != nil && *run.Kept.Report != "" {
				continue
			}
			if token, ours := run.ClaimOf(projectToken); ours {
				workers = append(workers, siblingWorker{issue: issue, root: issues[issue.Tree], step: step, run: run})
				keys = append(keys, record.RunKey(token, issue, run.Role))
			}
		}
	}
	ownerClaims, err := store.RoleClaims(ctx, tx, ownerTokens)
	if err != nil {
		return err
	}
	for key, token := range owners {
		if !siblingHeld(ownerClaims[token]) {
			delete(waiting, key)
		}
	}
	roleRuns, err := store.RoleRuns(ctx, tx, keys)
	if err != nil {
		return err
	}
	var candidates []workflowcore.StepEntryCandidate
	for i := range workers {
		w := &workers[i]
		if len(waiting[w.issue.Key]) == 0 {
			continue
		}
		held := roleRuns[w.run.Claim]
		active, err := w.hasDelivery(ctx, tx, store, held)
		if err != nil {
			return err
		}
		if active {
			delete(waiting, w.issue.Key)
			continue
		}
		if w.canRepair(held) {
			candidates = append(candidates, workflowcore.StepRepairCandidate(&w.run, held, w.root))
		}
	}
	repairs, err := workflowcore.StepEntryRepairs(ctx, tx, store, project, candidates)
	if err != nil {
		return err
	}
	for _, w := range workers {
		held := roleRuns[w.run.Claim]
		if len(waiting[w.issue.Key]) == 0 || !w.canRepair(held) {
			continue
		}
		current, ok := w.run.Phase()
		if !ok {
			current = w.step.Phase
		}
		if workflowcore.CanRepairStepEntry(w.run, held, w.issue, w.root, current, repairs[w.run.Ref]) {
			delete(waiting, w.issue.Key)
		}
	}
	return nil
}

func (w siblingWorker) canRepair(held record.RoleRun) bool {
	c := held.Claim
	return w.run.Entry.Entry > 0 && record.InWorkflow(w.issue) && record.InWorkflow(w.root) && w.root.HandedOver &&
		(c == nil || c.State != supervise.StateRetired) && !siblingHeld(c)
}

func siblingHeld(c *record.RoleClaim) bool {
	return c != nil && c.State == supervise.StateSuspended && c.SuspendedBy.Holds()
}

func (w siblingWorker) hasDelivery(ctx context.Context, tx pgx.Tx, store record.Store, held record.RoleRun) (bool, error) {
	c := held.Claim
	if siblingHeld(c) {
		return false, nil
	}
	if c != nil && c.Tree == w.issue.Tree && slices.Contains(supervise.LiveStates(), c.State) {
		return true, nil
	}
	if c != nil && !supervise.FailedOrRetired(c.State) && record.PhaseEntryPending(c, w.issue, w.run, w.step.Phase) {
		return true, nil
	}
	stop := record.ActingStop(held, w.root)
	for _, queued := range held.Queued {
		if !record.PhaseStartActs(queued, stop, w.issue, w.run, w.step.Phase) {
			continue
		}
		if c != nil && c.State == supervise.StateFailed && queued.Request.RuleResume {
			continue
		}
		if c == nil || c.State != supervise.StateRetired {
			return true, nil
		}
		before, err := store.StartPredatesRetirement(ctx, tx, queued.ID, w.run.Claim)
		if err != nil || !before {
			return !before, err
		}
	}
	return false, nil
}
