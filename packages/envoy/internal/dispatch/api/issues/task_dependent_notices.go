package issues

import (
	"context"

	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/legionkit"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/workflowstore"
)

// Read the slot's launch before the plan sync removes its current attempt.
func readPlanCancellationNotices(ctx context.Context, tx pgx.Tx, issue string, previous *workflowstore.Plan, reasons map[string]string) (workers, architect []legionkit.TaskNoticeMessage, err error) {
	keys := make([]string, 0, len(reasons))
	for _, task := range previous.Tasks {
		if _, cancelled := reasons[task.ID]; cancelled {
			keys = append(keys, task.TaskKey())
		}
	}
	rows, err := tx.Query(ctx, `
		select s.task_id, last.session
		from workflow_task_slots s
		join lateral (
			select l.session, l.retired, l.ended_at
			from workflow_run_launches l
			where l.issue_key = s.issue_key and l.run_id = s.attempt
			order by l.launch desc limit 1
		) last on not last.retired and last.ended_at is null and last.session <> ''
		where s.issue_key = $1 and s.task_key = any($2::text[]) and not s.cancelled and s.closed_at is null
		order by s.task_key
	`, issue, keys)
	if err != nil {
		return nil, nil, err
	}
	workers, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (legionkit.TaskNoticeMessage, error) {
		var notice legionkit.TaskNoticeMessage
		var task string
		if err := row.Scan(&task, &notice.Session); err != nil {
			return legionkit.TaskNoticeMessage{}, err
		}
		notice.Body = fmt.Sprintf("Task `%s` was cancelled. Reason: %s", task, reasons[task])
		return notice, nil
	})
	if err != nil {
		return nil, nil, err
	}
	architect, err = cancelledTaskPullNotices(ctx, tx, issue, keys, reasons)
	return workers, architect, err
}

// Read obsolete open pulls before plan sync retires the original slot. The
// owner closes them; cancellation only sends a notice to the current architect.
func cancelledTaskPullNotices(ctx context.Context, tx pgx.Tx, issue string, keys []string, reasons map[string]string) ([]legionkit.TaskNoticeMessage, error) {
	type originalPull struct {
		task string
		ref  report.ResultPullRequest
	}
	rows, err := tx.Query(ctx, `
		select slot.task_id, pull.repo, pull.number
		from workflow_task_slots slot
		join workflow_task_pull_requests binding using (issue_key, task_key)
		join pull_request_heads pull on pull.repo = binding.repo and pull.number = binding.number and pull.issue_key = slot.issue_key
		where slot.issue_key = $1 and slot.task_key = any($2::text[]) and not slot.cancelled and pull.state = 'open'
		order by pull.repo, pull.number
	`, issue, keys)
	if err != nil {
		return nil, err
	}
	bound, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (originalPull, error) {
		var pull originalPull
		err := row.Scan(&pull.task, &pull.ref.Repository, &pull.ref.Number)
		return pull, err
	})
	if err != nil {
		return nil, err
	}
	workflow, err := workflowstore.ReadTaskWorkflow(ctx, tx, issue)
	if err != nil {
		return nil, err
	}
	seen := make(map[report.ResultPullRequest]bool, len(bound))
	var notices []legionkit.TaskNoticeMessage
	add := func(task string, pull report.ResultPullRequest) {
		pull.Repository = strings.ToLower(pull.Repository)
		if seen[pull] {
			return
		}
		seen[pull] = true
		notices = append(notices, legionkit.TaskNoticeMessage{Body: fmt.Sprintf(
			"Task `%s` was cancelled. Its obsolete pull request https://github.com/%s/pull/%d is still open for its owner to close. Reason: %s",
			task, pull.Repository, pull.Number, reasons[task])})
	}
	for _, pull := range bound {
		add(pull.task, pull.ref)
	}
	for index := range workflow.Attempts {
		a := &workflow.Attempts[index]
		if !workflowstore.PlanTask(a.Definition).ProducesWork() || !slices.Contains(keys, a.TaskKey) {
			continue
		}
		slot := workflow.Slot(a.TaskKey)
		if slot == nil || slot.Cancelled {
			continue
		}
		if pull := workflow.ReportedPull(a); pull != nil && pull.State == "open" && pull.HeadRepository != "" {
			add(slot.ID, report.ResultPullRequest{Repository: pull.Repository, Number: pull.Number})
		}
	}
	if len(notices) == 0 {
		return nil, nil
	}
	architect, err := core.CurrentTaskArchitect(ctx, tx, issue)
	if err != nil || architect == "" {
		return nil, err
	}
	for index := range notices {
		notices[index].Session = architect
	}
	return notices, nil
}
