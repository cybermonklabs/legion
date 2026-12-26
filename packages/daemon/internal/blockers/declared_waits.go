package blockers

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/plan"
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
	token claim.Token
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
	for _, key := range parallel {
		issue := issues[key]
		root := issues[issue.Tree]
		var owner claim.Token
		for _, step := range otherSteps(issue, waiting[key]) {
			run, found := record.RunOfStep(runs, key, step)
			if step.Role == claim.RoleArchitect {
				if owner == "" {
					owner, err = record.OwnerClaim(issue)
					if err != nil {
						return err
					}
					keys = append(keys, record.RunKey(owner, issue, step.Role))
				}
				workers = append(workers, siblingWorker{issue: issue, root: root, step: step, run: run, token: owner})
				continue
			}
			if !found || run.Ref.Generation() != issue.Generation {
				continue
			}
			if run.Mark != record.RunOpen || run.Kept.Report != nil && *run.Kept.Report != "" {
				continue
			}
			if token, ours := run.ClaimOf(projectToken); ours {
				workers = append(workers, siblingWorker{issue: issue, root: root, step: step, run: run, token: token})
				keys = append(keys, record.RunKey(token, issue, run.Role))
			}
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
		held := roleRuns[w.token]
		active, err := w.hasDelivery(ctx, tx, store, held)
		if err != nil {
			return err
		}
		if active {
			delete(waiting, w.issue.Key)
			continue
		}
		if w.canRepair() {
			candidates = append(candidates, workflowcore.StepRepairCandidate(&w.run, held, w.root))
		}
	}
	repairs, err := workflowcore.StepEntryRepairs(ctx, tx, store, project, candidates)
	if err != nil {
		return err
	}
	for _, w := range workers {
		held := roleRuns[w.token]
		if len(waiting[w.issue.Key]) == 0 || !w.canRepair() {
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

func (w siblingWorker) canRepair() bool {
	return w.step.Role != claim.RoleArchitect && w.run.Entry.Entry > 0 &&
		record.InWorkflow(w.issue) && record.InWorkflow(w.root) && w.root.HandedOver && !w.root.Lingers()
}

func (w siblingWorker) hasDelivery(ctx context.Context, tx pgx.Tx, store record.Store, held record.RoleRun) (bool, error) {
	c := held.Claim
	stop := record.ActingStop(held, w.root)
	var state supervise.ClaimState
	if c != nil {
		state = c.State
		if stop == 0 && c.Tree == w.issue.Tree && slices.Contains(supervise.LiveStates(), state) {
			return true, nil
		}
	}
	for _, queued := range held.Queued {
		q := queued.Request
		if queued.ID <= stop || !q.StartsWork() || !w.startServesSibling(q) {
			continue
		}
		check, err := record.CheckQueuedStart(ctx, tx, store, w.issue, w.token, q, state)
		if err != nil {
			return false, err
		}
		if check.Refusal != "" || q.WaitID != "" && check.WaitRun != w.run.Ref {
			continue
		}
		if state == supervise.StateQueued && q.Agent == "" {
			expected := plan.AgentID(w.step.Agent)
			if q.WaitID != "" && check.WaitRun.Kind() == record.PlaceStep {
				expected, err = record.WaitRunAgent(ctx, tx, store, check.WaitRun)
				if err != nil {
					return false, err
				}
			}
			_, saved, err := store.ClaimSession(ctx, tx, w.token)
			if err != nil {
				return false, err
			}
			if expected != "" && saved != "" && saved != expected {
				continue
			}
		}
		return true, nil
	}
	return false, nil
}

func (w siblingWorker) startServesSibling(q record.SuperviseRequest) bool {
	if q.Role != w.step.Role || q.CheckLook != 0 || !q.CheckOpenedAt.IsZero() || q.RetroRun != 0 || q.RetroWake {
		return false
	}
	if q.WaitID != "" {
		return true
	}
	if q.Phase != "" && q.Phase != w.step.Phase {
		return false
	}
	if w.step.Role != claim.RoleArchitect {
		return q.Phase != "" && record.StepWorkMatches(w.run, q.PlanTask, q.Branch)
	}
	return (q.PlanTask == "" || q.PlanTask == w.step.Task) &&
		(q.OwnerStep == nil || *q.OwnerStep == w.run.Ref.Notice())
}
