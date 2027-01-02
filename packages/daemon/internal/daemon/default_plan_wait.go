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
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const (
	defaultPlanOfferedSource = "task-default-plan-offered"
	defaultPlanToldSource    = "task-default-plan-told"
	defaultPlanTurnWait      = 10 * time.Minute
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
	var waits, offered, unheard bool
	var told time.Time
	var architects []record.HolderClaim
	var reported map[claim.Token]bool
	err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		waits, offered, unheard, architects = false, false, false, nil
		claims, err := w.records.HolderClaimsOfIssue(ctx, tx, w.projectID, w.dispatchProject, issue)
		if err != nil {
			return err
		}
		architects = slices.DeleteFunc(claims, func(c record.HolderClaim) bool {
			return c.Role != claim.RoleArchitect || supervise.IsGone(c.State)
		})
		if len(architects) == 0 {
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
		err = tx.QueryRow(ctx, `select processed_at from processed_events where source = $1 and event_id = $2`, defaultPlanToldSource, key).Scan(&told)
		if errors.Is(err, pgx.ErrNoRows) {
			waits = true
			return nil
		}
		if err != nil {
			return fmt.Errorf("read when the architect of %s was asked about its default plan: %w", issue, err)
		}
		for _, c := range architects {
			ended, atWork := lastTurnOf(c)
			waits = waits || atWork
			unheard = unheard || !atWork && !ended.After(told)
		}
		unheard = unheard && w.clockNow().Before(told.Add(defaultPlanTurnWait))
		if waits = waits || unheard; !waits {
			reported, err = reportedBackgroundWork(ctx, tx, architects)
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
	if unheard {
		w.taskIssues.deferRead(intake.IssueHint{Issue: snapshot.Issue, Revision: snapshot.Revision})
	}
	if !waits && !w.helperWorks(ctx, snapshot, architects, reported) {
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

func defaultPlanOfferOf(row record.OutboxRow) (record.Notice, bool) {
	if row.Kind != record.OutboxKindNotice {
		return record.Notice{}, false
	}
	payload, err := record.DecodeOutboxPayload(row)
	notice, ok := payload.(record.Notice)
	return notice, err == nil && ok && isDefaultPlanOffer(notice)
}

func (r *outbox) recordDefaultPlanOffer(ctx context.Context, tx pgx.Tx, row record.OutboxRow) error {
	notice, offers := defaultPlanOfferOf(row)
	if !offers {
		return nil
	}
	if _, err := tx.Exec(ctx, `insert into processed_events (source, event_id, processed_at) values ($1, $2, $3) on conflict do nothing`,
		defaultPlanToldSource, defaultPlanKey(row.Issue, notice.Version), r.now()); err != nil {
		return fmt.Errorf("record when the architect of %s was asked about its default plan: %w", row.Issue, err)
	}
	if r.wakeFoldTasks != nil {
		pg.OnCommit(ctx, func() { r.wakeFoldTasks(row.Issue) })
	}
	return nil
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

func lastTurnOf(c record.HolderClaim) (ended time.Time, atWork bool) {
	starts := c.State != supervise.StateQueued && supervise.IsStarting(c.State)
	if starts || c.Pending || !c.StartQueuedAt.IsZero() || !c.StartOwedSince.IsZero() {
		return time.Time{}, true
	}
	if _, open := supervise.OpenTurnOf(c.LastTurnStart, c.LastTurnEnd); open && c.State == supervise.StateWorking {
		return c.ProcessEndedAt, c.ProcessEndedAt.IsZero()
	}
	return c.LastTurnEnd, false
}

func (w *workflowRuntime) readAtTurnWaitEnd(issue string, told time.Time) {
	if w.taskIssues == nil {
		return
	}
	if _, set := w.defaultPlanTurnWaits.LoadOrStore(issue, true); set {
		return
	}
	w.refresherClock().AfterFunc(told.Add(defaultPlanTurnWait).Sub(w.clockNow()), func() {
		w.defaultPlanTurnWaits.Delete(issue)
		w.readAdmittedTask(issue)
	})
}

func reportedBackgroundWork(ctx context.Context, tx pgx.Tx, architects []record.HolderClaim) (map[claim.Token]bool, error) {
	var tokens []string
	for _, c := range architects {
		if c.ProcessEndedAt.IsZero() {
			tokens = append(tokens, string(c.Token))
		}
	}
	rows, err := tx.Query(ctx, `select token from claims where token = any($1::text[]) and activity_background`, tokens)
	if err != nil {
		return nil, fmt.Errorf("read the background work of the architect: %w", err)
	}
	working, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the background work of the architect: %w", err)
	}
	reported := make(map[claim.Token]bool, len(working))
	for _, token := range working {
		reported[claim.Token(token)] = true
	}
	return reported, nil
}

func (w *workflowRuntime) helperWorks(ctx context.Context, snapshot dispatch.WorkflowSnapshot, architects []record.HolderClaim, reported map[claim.Token]bool) bool {
	for _, c := range architects {
		run, launched := w.agentRuns.livingRun(c.Token)
		if !launched || w.idleRuntime == nil {
			if reported[c.Token] {
				return true
			}
			continue
		}
		if w.launcherSaysWork(ctx, launcherAgent{token: c.Token, run: run}) != claim.WorkSettled {
			if w.taskIssues != nil {
				w.taskIssues.deferRead(intake.IssueHint{Issue: snapshot.Issue, Revision: snapshot.Revision})
			}
			return true
		}
	}
	return false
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
