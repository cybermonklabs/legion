package daemon

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const (
	defaultPlanOfferedSource = "task-default-plan-offered"
	defaultPlanToldSource    = "task-default-plan-told"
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
		generation := int(snapshot.Plan.Generation)
		key := defaultPlanKey(issue, generation)
		offered, err = w.queueNoticeOnce(ctx, tx, issue, defaultPlanOfferedSource, key, record.Notice{Kind: "plan-not-taken",
			Role: claim.RoleArchitect, Version: generation, Reason: fmt.Sprintf(
				"The planner of the default plan of %s is done, and the next tasks of that plan wait for your decision: %s. "+
					"If you register a plan, they never start and the tasks of your plan run. "+
					"If you end your turn with no registered plan and no helper or background job still at work, they start.",
				issue, strings.Join(ready, ", "))})
		if err != nil {
			return err
		}
		var unsent bool
		var told *time.Time
		if err := tx.QueryRow(ctx, `select
				exists (select 1 from outbox where kind = $1 and issue = $2 and payload->>'kind' = 'plan-not-taken' and (payload->>'version')::bigint = $3),
				(select processed_at from processed_events where source = $4 and event_id = $5)`,
			string(record.OutboxKindNotice), issue, generation, defaultPlanToldSource, key).Scan(&unsent, &told); err != nil {
			return fmt.Errorf("read when the architect of %s was asked about its default plan: %w", issue, err)
		}
		if unsent {
			waits = true
			return nil
		}
		var since time.Time
		if told != nil {
			since = *told
		}
		waits = slices.ContainsFunc(claims, func(c record.HolderClaim) bool { return stillDecides(c, since) })
		if !waits {
			waits, err = backgroundWorkRuns(ctx, tx, claims)
		}
		return err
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

func defaultPlanKey(issue string, generation int) string {
	return fmt.Sprintf("%s %d", issue, generation)
}

func isDefaultPlanOffer(notice record.Notice) bool {
	return notice.Kind == "plan-not-taken" && notice.Version != 0
}

func (r *outbox) publishDefaultPlanOffer(ctx context.Context, row record.OutboxRow, notice record.Notice,
	publish func() (notify.Published, error),
) (notify.Published, error) {
	if !isDefaultPlanOffer(notice) {
		return publish()
	}
	key := defaultPlanKey(row.Issue, notice.Version)
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `insert into processed_events (source, event_id, processed_at) values ($1, $2, $3) on conflict do nothing`,
			defaultPlanToldSource, key, r.now())
		return err
	}); err != nil {
		return notify.Published{}, fmt.Errorf("record when the architect of %s is asked about its default plan: %w", row.Issue, err)
	}
	taken, published := publish()
	if !reachedNobody(published) {
		return taken, published
	}
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().ForgetProcessed(ctx, tx, defaultPlanToldSource, key)
	}); err != nil {
		return taken, errors.Join(published, err)
	}
	return taken, published
}

func reachedNobody(published error) bool {
	var refused notify.ErrRefusedByHolder
	var denied notify.ErrPublishDenied
	var message notify.ErrMessageRefused
	var ended *notify.EndedError
	return errors.Is(published, notify.ErrNoHolder) || errors.Is(published, notify.ErrHolderUnresponsive) ||
		errors.As(published, &refused) || errors.As(published, &denied) || errors.As(published, &message) || errors.As(published, &ended)
}

func (r *outbox) readAfterDefaultPlanOffer(row record.OutboxRow) {
	if row.Kind != record.OutboxKindNotice || r.wakeFoldTasks == nil {
		return
	}
	payload, err := record.DecodeOutboxPayload(row)
	if err != nil {
		return
	}
	if notice, ok := payload.(record.Notice); ok && isDefaultPlanOffer(notice) {
		r.wakeFoldTasks(row.Issue)
	}
}

func tasksAfterDefaultPlanner(snapshot dispatch.WorkflowSnapshot) map[string]bool {
	plan := snapshot.NativePlan()
	if plan == nil || plan.Source != record.PlanSourceDefault ||
		cmp.Or(plan.Group, string(config.PlanGroupOwner)) != string(config.PlanGroupOwner) {
		return nil
	}
	planned, after := make(map[string]bool), make(map[string]bool)
	architects := make(map[string]bool)
	for _, task := range plan.Tasks {
		planned[task.ID] = task.Type == "planning" || task.Role == string(claim.RolePlanner)
		architects[task.ID] = taskAgentIdentity(task.Agent) == string(claim.RoleArchitect)
	}
	for range plan.Tasks {
		for _, task := range plan.Tasks {
			if !planned[task.ID] && slices.ContainsFunc(task.Needs, func(need string) bool { return planned[need] || after[need] }) {
				after[task.ID] = true
			}
		}
	}
	maps.DeleteFunc(after, func(task string, _ bool) bool { return architects[task] })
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

func backgroundWorkRuns(ctx context.Context, tx pgx.Tx, claims []record.HolderClaim) (bool, error) {
	var tokens []string
	for _, c := range claims {
		if c.ProcessEndedAt.IsZero() {
			tokens = append(tokens, string(c.Token))
		}
	}
	var runs bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from claims where token = any($1::text[]) and activity_background
			and (last_turn_start is null or activity_at >= last_turn_start))`, tokens).Scan(&runs); err != nil {
		return false, fmt.Errorf("read the background work of the architect: %w", err)
	}
	return runs, nil
}

type architectActivity struct {
	*store.Store
	workflow *workflowRuntime
}

func (a architectActivity) PutClaimActivity(ctx context.Context, token claim.Token, generation uint64, activity claim.SessionActivity) (bool, error) {
	known, err := a.Store.PutClaimActivity(ctx, token, generation, activity)
	if err != nil || !known || activity.BackgroundWork.Running || a.workflow == nil || a.workflow.taskIssues == nil {
		return known, err
	}
	if issue, held := token.IssueKey(); held {
		if _, planWaits := a.workflow.defaultPlanWaits.Load(issue); planWaits {
			a.workflow.readAdmittedTask(issue)
		}
	}
	return known, nil
}
