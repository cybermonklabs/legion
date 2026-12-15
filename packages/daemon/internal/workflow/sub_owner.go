package workflow

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// startSubOwner records the task-bound attempt before it queues its fenced delivery.
func (e *Engine) startSubOwner(ctx context.Context, tx pgx.Tx, s TaskScope) (record.Issue, error) {
	issue := s.issue
	task, ok := s.plan.TaskOf(s.walk.Task)
	if !ok || task.Owner == "" {
		return issue, fmt.Errorf("start sub-owner of %s: task %s has no sub-owner", issue.Key, s.walk.Task)
	}
	current, open, err := e.store.OwnerRunOfTask(ctx, tx, s.taskID)
	if err != nil {
		return issue, err
	}
	if !open {
		var token claim.Token
		previous, exists, err := e.store.LatestOwnerRunOfTask(ctx, tx, s.taskID)
		if err != nil {
			return issue, err
		}
		if exists {
			token = previous.Claim
		} else {
			project, err := claim.ProjectToken(issue.Project)
			if err != nil {
				return issue, err
			}
			claims, err := e.store.IssueClaims(ctx, tx, project, issue.Key)
			if err != nil {
				return issue, err
			}
			used := make(map[claim.Token]bool, len(claims))
			for _, held := range claims {
				used[held.Token] = true
			}
			for _, other := range s.plan.Tasks {
				if other.Owner == "" || other.Task == task.Task {
					continue
				}
				prior, held, err := e.store.LatestOwnerRunOfTask(ctx, tx, other.ID)
				if err != nil {
					return issue, err
				}
				if held {
					used[prior.Claim] = true
				}
			}
			for number := 1; ; number++ {
				name := claim.RoleAgentName(claim.RoleSubOwner)
				if number >= claim.FirstAgentNumber {
					name = claim.NumberedAgentName(claim.RoleSubOwner, number)
				}
				token, err = claim.AgentToken(project, issue.Key, name)
				if err != nil {
					return issue, err
				}
				if !used[token] {
					break
				}
			}
		}
		current, err = e.store.StartOwnerRun(ctx, tx, s.taskID, token, claim.Role(task.Owner), e.now())
		if err != nil {
			return issue, err
		}
	}
	if err := e.store.MoveTask(ctx, tx, s.taskID, record.TaskPlace{Kind: record.PlaceOwner}, record.TaskRunning); err != nil {
		return issue, err
	}
	issue.OwnState = record.IssueStateNone
	issue, err = e.writeIssue(ctx, tx, issue)
	if err != nil {
		return issue, err
	}
	text := fmt.Sprintf("Issue: %s. Task: %s.\nOwner run: %s.\n\n%s", issue.Key, task.Task, current.ID.String(), task.BlockText)
	if err := e.enqueue(ctx, tx, issue.Key, record.SuperviseRequest{
		Op: "start", Tree: issue.Tree, Role: claim.RoleSubOwner, Claim: current.Claim,
		Task: text, PlanTask: task.Task, Generation: issue.Generation, Phase: phase.Step, OwnerRunID: current.ID.String(),
	}); err != nil {
		return issue, err
	}
	return issue, nil
}

// fenceOwnerRuns prevents delayed starts and reports from acting after an issue leaves its run.
func (e *Engine) fenceOwnerRuns(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil || stored == nil {
		return err
	}
	for _, task := range stored.Tasks {
		if task.Owner == "" {
			continue
		}
		run, open, err := e.store.OwnerRunOfTask(ctx, tx, task.ID)
		if err != nil {
			return err
		}
		if !open {
			continue
		}
		stopped, err := e.store.StopOwnerRun(ctx, tx, run.ID)
		if err != nil {
			return err
		}
		if !stopped {
			return fmt.Errorf("fence the sub-owner of task %s of %s: its run changed", task.Task, issue.Key)
		}
	}
	return nil
}

// planGiver rechecks the owner attempt under the fact lock, after the API's earlier read.
func (e *Engine) planGiver(ctx context.Context, tx pgx.Tx, fact intake.PlanGiven) (plan.Giver, *intake.Refusal, error) {
	if fact.OwnerRunID == "" {
		return "", nil, nil
	}
	stale := func() *intake.Refusal {
		return refused("OWNER_RUN_STALE", "the sub-owner attempt is no longer current for this issue; nothing was recorded").Refusal
	}
	id, err := record.ParseOwnerRunID(fact.OwnerRunID)
	if err != nil {
		return "", stale(), nil
	}
	issue, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil {
		return "", nil, err
	}
	if issue == nil || issue.Generation != fact.Generation {
		return "", stale(), nil
	}
	run, open, err := e.store.OwnerRunOfClaim(ctx, tx, issue.Key, issue.Generation, fact.GivenBy)
	if err != nil {
		return "", nil, err
	}
	if !open || run.ID.String() != id.String() || run.Claim != fact.GivenBy {
		return "", stale(), nil
	}
	taskID := run.ID.Task()
	if taskID.Issue() != issue.Key || taskID.Generation() != issue.Generation {
		return "", stale(), nil
	}
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return "", nil, err
	}
	task, ok := stored.TaskOf(taskID.String())
	if !ok || task.ID != taskID || task.Owner == "" || task.State != record.TaskRunning ||
		task.Place.Kind != record.PlaceOwner || claim.Role(task.Owner) != run.Role {
		return "", stale(), nil
	}
	return plan.Giver(task.Task), nil, nil
}

// stopOwnerParts checks every descendant before stopping any, so a refusal leaves the subtree intact.
func (e *Engine) stopOwnerParts(ctx context.Context, tx pgx.Tx, issue record.Issue, stored *record.StoredPlan, owner, why string) (*intake.Refusal, error) {
	children := make(map[string][]string)
	for _, task := range stored.Tasks {
		if task.PartOf != "" {
			children[task.PartOf] = append(children[task.PartOf], task.Task)
		}
	}
	pending := []string{owner}
	seen := map[string]bool{owner: true}
	var descendants []string
	for len(pending) != 0 {
		parent := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		for _, id := range children[parent] {
			if seen[id] {
				continue
			}
			seen[id] = true
			pending = append(pending, id)
			task, ok := stored.TaskOf(id)
			if !ok || task.State == record.TaskStopped || task.State == record.TaskDone || task.State == record.TaskLeft {
				continue
			}
			scope, ok := scopeOn(issue, stored, id)
			if !ok {
				return nil, fmt.Errorf("stop part %s of %s: its task is missing", id, owner)
			}
			if refusal := stopRefusal(scope); refusal != nil {
				return refusal, nil
			}
			descendants = append(descendants, id)
		}
	}
	for _, id := range descendants {
		now, err := e.store.Issue(ctx, tx, issue.Key)
		if err != nil {
			return nil, err
		}
		if now == nil {
			return nil, fmt.Errorf("stop part %s: issue %s is missing", id, issue.Key)
		}
		scope, err := e.scopeOf(ctx, tx, *now, id)
		if err != nil {
			return nil, err
		}
		if refusal, err := e.stopTask(ctx, tx, scope, why, why, stepStopped, false); err != nil || refusal != nil {
			return refusal, err
		}
	}
	return nil, nil
}
