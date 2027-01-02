package daemon

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const (
	defaultPlanOfferedSource = "task-default-plan-offered"
	defaultTasksWaitLine     = "legion daemon holds the tasks after the default planner until the architect registers a plan or ends its turn"
	defaultTasksStartLine    = "legion daemon starts the tasks after the default planner: no architect is still deciding on a plan of its own"
)

func (w *workflowRuntime) defaultTasksWaiting(ctx context.Context, snapshot dispatch.WorkflowSnapshot, local taskIssueFacts) (map[string]bool, error) {
	issue, after := snapshot.Issue, tasksAfterDefaultPlanner(snapshot)
	var ready []string
	for _, slot := range snapshot.Tasks {
		if slot.Ready && !slot.Cancelled && after[slot.ID] {
			ready = append(ready, slot.ID)
		}
	}
	if len(ready) == 0 || !local.admitted || !snapshot.Open || taskIssueStopped(snapshot, local) {
		w.defaultPlanWaits.Delete(issue)
		return nil, nil
	}
	w.defaultPlanWaits.Store(issue, true)
	slices.Sort(ready)
	var waits, offered bool
	err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		waits, offered = false, false
		claims, err := w.records.HolderClaimsOfIssue(ctx, tx, w.projectID, w.dispatchProject, issue)
		if err != nil {
			return err
		}
		claims = slices.DeleteFunc(claims, func(c record.HolderClaim) bool {
			return c.Role != claim.RoleArchitect || supervise.IsGone(c.State)
		})
		if len(claims) == 0 {
			return nil
		}
		key := issue + " " + snapshot.Plan.ID
		offered, err = w.queuePlanChoiceOnce(ctx, tx, issue, defaultPlanOfferedSource, key, fmt.Sprintf(
			"The planner of the default plan of %s is done, and the next tasks of that plan wait for your decision: %s. "+
				"If you register a plan, they never start and the tasks of your plan run. "+
				"If you end your turn without a registered plan, they start.", issue, strings.Join(ready, ", ")))
		if err != nil {
			return err
		}
		var since time.Time
		if err := tx.QueryRow(ctx, `update processed_events set processed_at = case
				when $3 or exists (select 1 from outbox where kind = $5 and issue = $6 and payload->>'kind' = 'plan-not-taken')
				then $4 else processed_at end
			where source = $1 and event_id = $2 returning processed_at`,
			defaultPlanOfferedSource, key, offered, w.clockNow(), string(record.OutboxKindNotice), issue).Scan(&since); err != nil {
			return fmt.Errorf("read when the architect of %s was asked about its default plan: %w", issue, err)
		}
		waits = slices.ContainsFunc(claims, func(c record.HolderClaim) bool { return stillDecides(c, since) })
		return nil
	})
	if err != nil {
		return nil, err
	}
	if offered {
		w.wakeOutbox(issue, record.OutboxKindNotice)
		w.log.Info(defaultTasksWaitLine, "issue", issue, "tasks", ready)
	}
	if !waits {
		w.defaultPlanWaits.Delete(issue)
		w.log.Info(defaultTasksStartLine, "issue", issue, "tasks", ready)
		return nil, nil
	}
	return after, nil
}

func tasksAfterDefaultPlanner(snapshot dispatch.WorkflowSnapshot) map[string]bool {
	plan := snapshot.NativePlan()
	if plan == nil || plan.Source != record.PlanSourceDefault ||
		cmp.Or(plan.Group, string(config.PlanGroupOwner)) != string(config.PlanGroupOwner) {
		return nil
	}
	planned, after := make(map[string]bool), make(map[string]bool)
	for _, task := range plan.Tasks {
		planned[task.ID] = task.Type == "planning" || task.Role == string(claim.RolePlanner)
	}
	for range plan.Tasks {
		for _, task := range plan.Tasks {
			if !planned[task.ID] && taskAgentIdentity(task.Agent) != string(claim.RoleArchitect) &&
				slices.ContainsFunc(task.Needs, func(need string) bool { return planned[need] || after[need] }) {
				after[task.ID] = true
			}
		}
	}
	if slices.ContainsFunc(snapshot.Tasks, func(slot dispatch.WorkflowTaskSlot) bool { return slot.Attempt != "" && after[slot.ID] }) ||
		slices.ContainsFunc(snapshot.Attempts, func(attempt dispatch.WorkflowAttempt) bool {
			return attempt.PlanID == plan.ID && after[cmp.Or(attempt.Definition.ID, attempt.Task)]
		}) {
		return nil
	}
	return after
}

func stillDecides(c record.HolderClaim, since time.Time) bool {
	starts := c.State != supervise.StateQueued && supervise.IsStarting(c.State)
	if starts || c.Pending || !c.StartQueuedAt.IsZero() || !c.StartOwedSince.IsZero() {
		return true
	}
	ended := c.LastTurnEnd
	if _, open := supervise.OpenTurnOf(c.LastTurnStart, c.LastTurnEnd); open && c.State == supervise.StateWorking {
		if c.ProcessEndedAt.IsZero() {
			return true
		}
		ended = c.ProcessEndedAt
	}
	return !ended.After(since)
}
