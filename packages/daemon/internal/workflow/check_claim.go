package workflow

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func (e *Engine) productionCheckWorker(ctx context.Context, tx pgx.Tx, issue record.Issue, check record.ProductionCheck, checks []record.ProductionCheck) (claim.Token, error) {
	if !claim.IsIssueKey(issue.Key) {
		return "", nil
	}
	project, err := claim.ProjectToken(issue.Project)
	if err != nil {
		return "", err
	}
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil || stored == nil {
		return "", err
	}
	var run record.Run
	var found bool
	if check.Task != "" {
		run, found, err = e.store.LastRunOfRole(ctx, tx, issue.Key, issue.Generation, check.Task, check.Role)
		if err != nil {
			return "", err
		}
	}
	usual, err := record.RunWorker(project, issue.Key, check.Role, run, found)
	if err != nil {
		return "", err
	}
	_, name, _ := usual.Cut()
	needed := false
	for _, task := range stored.Tasks {
		if task.Task == check.Task || task.State == record.TaskDone || task.State == record.TaskLeft {
			continue
		}
		for _, step := range stored.Steps[task.Task] {
			_, actual := record.PlaceAgents(step, true, claim.Role(step.Role))
			if step.AgentName() == name || actual == name {
				needed = true
				break
			}
		}
		if needed {
			break
		}
	}
	for _, other := range checks {
		if !other.Open() || ofRunBefore(other, issue.Generation) || needed {
			continue
		}
		assigned, err := checkWorker(ctx, e.store, tx, issue, other)
		if err != nil {
			return "", err
		}
		needed = needed || assigned == usual
	}
	if !needed && found {
		wrote, err := e.checkWorkerAuthored(ctx, tx, issue, stored, check.Task, usual)
		if err != nil {
			return "", err
		}
		if !wrote {
			return usual, nil
		}
	}
	claims, err := e.store.IssueClaims(ctx, tx, project, issue.Key)
	if err != nil {
		return "", err
	}
	if !needed && !found && !slices.ContainsFunc(claims, func(c record.IssueClaim) bool { return c.Token == usual }) {
		return usual, nil
	}
	for n := 1; ; n++ {
		slot := claim.CheckAgentName(issue.Generation, n)
		if pods.ClaimNameReserved(ctx, slot, check.Role) || slices.ContainsFunc(stored.Roles, func(role record.PlanRole) bool { return role.Role == string(slot) }) {
			continue
		}
		token, err := claim.AgentToken(project, issue.Key, slot)
		if err != nil {
			return "", err
		}
		if slices.ContainsFunc(claims, func(c record.IssueClaim) bool { return c.Token == token }) ||
			slices.ContainsFunc(checks, func(c record.ProductionCheck) bool { return c.Worker == token }) {
			continue
		}
		used := false
		for _, steps := range stored.Steps {
			if slices.ContainsFunc(steps, func(step record.PlanStep) bool { return step.AgentName() == slot }) {
				used = true
				break
			}
		}
		if !used {
			return token, nil
		}
	}
}

func (e *Engine) checkWorkerAuthored(ctx context.Context, tx pgx.Tx, issue record.Issue, stored *record.StoredPlan, task string, worker claim.Token) (bool, error) {
	inputs := slices.DeleteFunc(stored.ImplementationInputs(task), func(id string) bool {
		row, ok := stored.TaskOf(id)
		return !ok || row.CarriedUnmerged()
	})
	return e.store.ImplementationChangedBy(ctx, tx, issue.Key, issue.Generation, append(inputs, task), worker)
}
