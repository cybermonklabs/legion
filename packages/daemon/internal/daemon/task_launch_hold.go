package daemon

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func (w *workflowRuntime) taskPersonHeld(ctx context.Context, issue, task string) (bool, error) {
	holds, err := store.ReadStandingPersonHolds(ctx, w.bootStore.Pool(), issue)
	if err != nil || len(holds) == 0 {
		return false, err
	}
	stage, err := store.ReadTaskWorkflowImport(ctx, w.bootStore.Pool(), issue)
	if err != nil {
		return false, err
	}
	legacy, err := importedLegacyTask(stage, task)
	if err != nil {
		return false, err
	}
	for _, hold := range holds {
		if hold.Task == "" || hold.Task == legacy {
			w.logPersonHold("task queue: a person hold refuses the task's launch", issue, task, hold)
			return true, nil
		}
	}
	return false, nil
}

func (w *workflowRuntime) issuePersonHeld(ctx context.Context, issue, refusal string) (bool, error) {
	holds, err := store.ReadStandingPersonHolds(ctx, w.bootStore.Pool(), issue)
	if err != nil {
		return false, err
	}
	for _, hold := range holds {
		if hold.Task == "" {
			w.logPersonHold(refusal, issue, "", hold)
			return true, nil
		}
	}
	return false, nil
}

func (w *workflowRuntime) logPersonHold(refusal, issue, task string, hold store.PersonHold) {
	w.log.Info(refusal, "issue", issue, "task", task, "held_task", hold.Task, "generation", hold.Generation,
		"hold_reason", hold.HoldReason, "waits_for", hold.WaitsFor, "hold", hold.ID, "conversion", hold.ConversionID)
}

func importedLegacyTask(stage store.TaskWorkflowImportStage, key string) (string, error) {
	if stage.ID == "" {
		return key, nil
	}
	var staged []legacyTaskDefinition
	if err := json.Unmarshal(stage.Tasks, &staged); err != nil {
		return "", fmt.Errorf("decode the staged tasks of import %s: %w", stage.ID, err)
	}
	for _, task := range staged {
		if task.ID == key && task.LegacyTask != "" {
			return task.LegacyTask, nil
		}
	}
	if len(stage.Payload) == 0 {
		return key, nil
	}
	var imported dispatch.TaskWorkflowImport
	if err := json.Unmarshal(stage.Payload, &imported); err != nil {
		return "", fmt.Errorf("decode the imported attempts of import %s: %w", stage.ID, err)
	}
	for _, attempt := range imported.Attempts {
		if attempt.Task == key && attempt.LegacyTask != "" {
			return attempt.LegacyTask, nil
		}
	}
	return key, nil
}

func (w *workflowRuntime) taskClaimHeld(ctx context.Context, issue, task string, worker claim.Token) (bool, error) {
	holds, err := store.ReadOnly(ctx, w.bootStore.Pool(), "read the hold of a task worker's claim", func(ctx context.Context, tx pgx.Tx) (map[claim.Token]store.ClaimHold, error) {
		return store.StandingClaimHoldsTx(ctx, tx, []claim.Token{worker})
	})
	hold, held := holds[worker]
	if err != nil || !held {
		return false, err
	}
	w.log.Info("task queue: a claim hold refuses the task worker's launch", "issue", issue, "task", task, "claim", worker,
		"class", hold.Class, "hold", hold.ID, "conversion", hold.ConversionID, "held_at", hold.HeldAt)
	return true, nil
}

func (w *workflowRuntime) claimHoldConsumed(c supervise.Claim) {
	if w.taskIssues == nil || w.life == nil || c.Issue == "" {
		return
	}
	go w.wakeTaskClaimSlot(pg.Worker(w.life, pg.ClassSupervise), c)
}
