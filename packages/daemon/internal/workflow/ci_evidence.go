package workflow

import (
	"cmp"
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cicase"
	coreworkflow "github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func (e *Engine) taskCIStates(ctx context.Context, tx pgx.Tx, s TaskScope, pr *record.PullRequest) (coreworkflow.TestedStates, error) {
	task, ok := s.plan.TaskOf(s.walk.Task)
	if !ok {
		return coreworkflow.TestedStates{}, nil
	}
	head, _, err := record.TaskCI(ctx, tx, task.ID)
	if err != nil {
		return coreworkflow.TestedStates{}, err
	}
	repo := s.issue.GitHubRepo
	if pr != nil {
		head, repo = cmp.Or(headOf(pr), head), pr.Repo
	}
	head = cmp.Or(head, task.JoinedHead, task.PassedHead)
	if head == "" {
		return coreworkflow.TestedStates{}, nil
	}
	held, err := e.store.HeadStates(ctx, tx, s.issue.Key, e.cfg.RepositoryRenames.CanonicalKey(repo), head)
	if err != nil {
		return coreworkflow.TestedStates{}, err
	}
	states := coreworkflow.TestedStates{Task: task.Task, Head: head, Repo: repo, SetKnown: held.Checks != nil, Checks: held.Checks}
	for _, check := range held.Checks {
		if state, ok := held.States[check]; ok {
			states.States = append(states.States, coreworkflow.CheckState{Check: check, State: state.State, CICase: state.CICase,
				Ended: state.CICase != "" && cicase.Ended(state.CICase)})
		}
	}
	return states, nil
}

func (e *Engine) stepCIBrief(ctx context.Context, tx pgx.Tx, s TaskScope, pr *record.PullRequest) (string, error) {
	if !e.cfg.TestingLeavesCI || record.CIFixStarting(ctx) != nil || !s.walk.Stored {
		return "", nil
	}
	step, ok := s.walk.stepAt(s.walk.Place)
	if !ok {
		return "", nil
	}
	head, ended, err := record.CIFixHeads(ctx, tx, s.taskID)
	if err != nil {
		return "", err
	}
	if head != "" && ended == "" {
		return fmt.Sprintf("\n\nThe implementer is running a CI fix at %s. Continue at the commit your step names. Do not push to the task branch. Leave the CI failure to the fix.", head), nil
	}
	if step.Type != plan.TypeImplementation {
		return "", nil
	}
	states, err := e.taskCIStates(ctx, tx, s, pr)
	if err != nil {
		return "", err
	}
	if failed := coreworkflow.CIFailedChecks(states); len(failed) > 0 {
		return fmt.Sprintf("\n\nCI checks %q failed at %s. Read their job logs before you make changes.", failed, states.Head), nil
	}
	return "", nil
}
