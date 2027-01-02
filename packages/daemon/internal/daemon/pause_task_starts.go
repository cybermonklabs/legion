package daemon

import (
	"cmp"
	"context"
	"errors"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
)

// pausedTaskStarts collects, during one reconcile of an issue, the starts that the open pause holds.
type pausedTaskStarts struct {
	rows []store.PauseTaskStart
	// failed names the tasks whose check failed in this reconcile.
	failed []string
	// examined is set once the reconcile has checked every task of the issue.
	examined bool
}

func (p *pausedTaskStarts) fail(task string) {
	if p != nil {
		p.failed = append(p.failed, task)
	}
}

func (p *pausedTaskStarts) examinedAll() {
	if p != nil {
		p.examined = true
	}
}

// record writes what the reconcile found and returns its result. After a reconcile without a failure,
// the rows are the issue's whole list. After a reconcile that checked every task and failed for some,
// the rows of the failed tasks stay as an earlier read recorded them, also when this reconcile read a
// task's start before its check failed, and every other row follows this read: a task that Dispatch
// withdrew leaves the pause. A reconcile that stopped before it checked the tasks changes nothing.
func (p *pausedTaskStarts) record(ctx context.Context, w *workflowRuntime, pause int64, issue string, result error) error {
	switch {
	case result == nil:
		return w.bootStore.ReplacePauseTaskStarts(ctx, pause, issue, p.rows, nil, w.clockNow())
	case p.examined:
		return errors.Join(result, w.bootStore.ReplacePauseTaskStarts(ctx, pause, issue, p.rows, p.failed, w.clockNow()))
	}
	return result
}

func (w *workflowRuntime) clearPausedTaskStarts(ctx context.Context, issue string) error {
	if w.pauses != nil {
		if id, paused := w.pauses.service.Paused(); paused {
			return w.bootStore.ReplacePauseTaskStarts(ctx, id, issue, nil, nil, w.clockNow())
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

// observeReturn records reported work that waits to be returned. Its next attempt does not exist yet.
func (p *pausedTaskStarts) observeReturn(slot dispatch.WorkflowTaskSlot) {
	if p != nil {
		p.rows = append(p.rows, store.PauseTaskStart{Task: slot.Key})
	}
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
		taken, err := w.readTakenPodPlaces(ctx, snapshot)
		if err != nil {
			return "", err
		}
		return claim.AgentToken(w.projectID, issue, taken.slotOf(taskAgentKey(snapshot, attempt)))
	}
	agent := taskAgentKey(snapshot, attempt)
	return claim.AgentToken(w.projectID, issue, taskWorkerName(agent, snapshot.Issue, slot.Key, outside, podSlot))
}
