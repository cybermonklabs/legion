package workflow

import (
	"context"
	"encoding/json"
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
	branch, known, _, err := record.TaskCI(ctx, tx, task.ID)
	if err != nil {
		return coreworkflow.TestedStates{}, err
	}
	repo := s.issue.GitHubRepo
	t := coreworkflow.Task{BranchHead: branch, BranchHeadKnown: known}
	if pr != nil && pr.State == record.PullRequestOpen {
		t.PullHead, t.PullState, repo = pr.HeadSHA, string(pr.State), pr.Repo
	}
	head := coreworkflow.CIHead(t)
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
	_, _, rawFix, err := record.TaskCI(ctx, tx, s.taskID)
	if err != nil {
		return "", err
	}
	if len(rawFix) != 0 {
		var fix coreworkflow.CIFix
		if err := json.Unmarshal(rawFix, &fix); err != nil {
			return "", fmt.Errorf("read the CI fix for task %s: %w", s.walk.Task, err)
		}
		if fix.EndHead == "" {
			return fmt.Sprintf("\n\nCI checks %q failed at %s. Leave these failures to the fix. Continue at the commit your step names. Do not push to the task branch.",
				fix.Checks, fix.Head), nil
		}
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
