package daemon

import (
	"cmp"
	"context"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/store"
)

type pausedTaskStarts struct {
	rows []store.PauseTaskStart
}

func (w *workflowRuntime) clearPausedTaskStarts(ctx context.Context, issue string) error {
	if w.pauses != nil {
		if id, paused := w.pauses.service.Paused(); paused {
			return w.bootStore.ReplacePauseTaskStarts(ctx, id, issue, nil, w.clockNow())
		}
	}
	return nil
}

func (p *pausedTaskStarts) observe(ctx context.Context, w *workflowRuntime, snapshot dispatch.WorkflowSnapshot, slot dispatch.WorkflowTaskSlot, attempt dispatch.WorkflowAttempt) error {
	if p == nil {
		return nil
	}
	start := store.PauseTaskStart{Task: slot.Key, Attempt: attempt.ID}
	if slot.Ready {
		p.rows = append(p.rows, start)
		return nil
	}
	if attempt.ID == "" || attempt.Report != nil {
		return nil
	}
	launch, found, err := w.bootStore.LatestTaskLaunch(ctx, snapshot.Issue, slot.Key, attempt.ID)
	if err != nil {
		return err
	}
	if found && launch.EndedAt == nil && launch.ProcessGeneration != 0 {
		c, present, err := w.bootStore.ReadClaim(ctx, launch.Claim)
		if err != nil {
			return err
		}
		if present && c.Generation == launch.ProcessGeneration && c.Locator != nil && c.ProcessEndedAt().IsZero() {
			return nil
		}
	}
	if found {
		start.Claim = launch.Claim
	} else if start.Claim, err = w.heldTaskStartClaim(ctx, snapshot, slot, attempt); err != nil {
		return err
	}
	p.rows = append(p.rows, start)
	return nil
}

func (w *workflowRuntime) heldTaskStartClaim(ctx context.Context, snapshot dispatch.WorkflowSnapshot, slot dispatch.WorkflowTaskSlot, attempt dispatch.WorkflowAttempt) (claim.Token, error) {
	issue := cmp.Or(attempt.TeamIssue, snapshot.Issue)
	outside := issue != snapshot.Issue
	var podSlot claim.Agent
	if outside {
		role := taskRuntimeRole(cmp.Or(attempt.Definition.Role, slot.Role))
		if placement, slot := outsideTaskPodSlot(w.outbox.supervisor.deps.Runtime, role); placement != nil {
			podSlot = slot
		}
	} else {
		queued, err := w.importedQueuedTaskDelivery(ctx, issue, attempt.ID)
		if err != nil || queued.ID != "" {
			return claim.Token(queued.Claim), err
		}
	}
	agent := taskAgentKey(snapshot, attempt)
	return claim.AgentToken(w.projectID, issue, taskWorkerName(agent, snapshot.Issue, slot.Key, outside, podSlot))
}
