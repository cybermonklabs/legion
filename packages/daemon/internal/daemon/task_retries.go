package daemon

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

type workerTaskRetries struct {
	work  *workflowRuntime
	store *store.Store
}

func (t *workerTaskRetries) HeldTask(ctx context.Context, c supervise.Claim) (api.HeldTask, error) {
	if c.Pending != nil && c.Pending.TaskLaunch != nil {
		launch := *c.Pending.TaskLaunch
		return api.HeldTask{Launch: &launch, Issues: []string{launch.Issue}}, nil
	}
	issues, err := t.store.TaskRetryIssues(ctx, c.Token)
	if err != nil {
		return api.HeldTask{}, err
	}
	return api.HeldTask{Issues: slices.DeleteFunc(issues, func(issue string) bool { return !t.work.taskIssues.reconciles(issue) })}, nil
}

func (t *workerTaskRetries) Retry(ctx context.Context, m *supervise.Machine, c supervise.Claim, held api.HeldTask, fresh bool,
	by supervise.Asker) error {
	retry := supervise.TaskRetry{Launch: held.Launch, Generation: c.Generation, StoppedRow: c.StoppedStartRow,
		Stopped: c.StopHolds(), Fresh: fresh, By: by, StartRow: t.startPastStop}
	if held.Launch != nil {
		retry.Binding = c.Pending.ID
		if c.StopHolds() || fresh {
			if err := t.endLaunch(ctx, c, *held.Launch); err != nil {
				return err
			}
		}
	}
	if err := m.PrepareTaskRetry(ctx, retry); err != nil {
		return err
	}
	for _, issue := range held.Issues {
		if err := t.work.wakeTaskIssue(ctx, issue); err != nil {
			return fmt.Errorf("read the tasks of %s again after the retry of %s: %w", issue, c.Token, err)
		}
	}
	return nil
}

func (t *workerTaskRetries) startPastStop(ctx context.Context, token claim.Token, mark int64) (int64, error) {
	return store.StartTaskRetryPastStop(ctx, t.store.Pool(), token, mark)
}

func (t *workerTaskRetries) endLaunch(ctx context.Context, c supervise.Claim, launch claim.TaskLaunch) error {
	err := t.store.EndStoppedTaskLaunch(ctx, c.Token, launch, c.Pending.TaskLaunchProof, c.StoppedStartRow, c.StopHolds(), c.Generation)
	if errors.Is(err, store.ErrTaskCustodyChanged) {
		return &supervise.RefusedError{State: c.State, Request: "retry the task launch", Err: fmt.Errorf(
			"%w; its stop and launch stay as they are: read the claim's state (`read_state`, or `legion claims list`), then send the retry again", err)}
	}
	return err
}
