package issues

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// Plan selection removes custody, so collect notice recipients before it runs.
func readPlanCancellationNotices(ctx context.Context, tx pgx.Tx, issue string, previous *workflowstore.Plan, reasons map[string]string) (workers, architect []legionkit.TaskNoticeMessage, err error) {
	workflow, err := workflowstore.ReadTaskWorkflow(ctx, tx, issue)
	if err != nil {
		return nil, nil, err
	}
	keys := make([]string, 0, len(reasons))
	for _, task := range previous.Tasks {
		reason, cancelled := reasons[task.ID]
		if !cancelled {
			continue
		}
		key := task.TaskKey()
		keys = append(keys, key)
		slot := workflow.Slot(key)
		if slot == nil || slot.Cancelled {
			continue
		}
		var body string
		first := len(workers)
		for _, launch := range workflow.UnendedTaskLaunches(workflow.Attempt(slot.Attempt)) {
			if launch.Session == "" || slices.ContainsFunc(workers[first:], func(notice legionkit.TaskNoticeMessage) bool {
				return notice.Session == launch.Session
			}) {
				continue
			}
			if body == "" {
				body = fmt.Sprintf("Task `%s` was cancelled. Reason: %s", task.ID, reason)
			}
			workers = append(workers, legionkit.TaskNoticeMessage{Session: launch.Session, Body: body})
		}
	}
	architect, err = cancelledTaskPullNotices(ctx, tx, workflow, keys, reasons)
	return workers, architect, err
}

// Read obsolete open pulls before plan sync retires the original slot. The
// owner closes them; cancellation only sends a notice to the current architect.
func cancelledTaskPullNotices(ctx context.Context, tx pgx.Tx, workflow *workflowstore.TaskWorkflow, keys []string, reasons map[string]string) ([]legionkit.TaskNoticeMessage, error) {
	issue := workflow.Issue
	type originalPull struct {
		task    string
		binding taskArchivePull
	}
	rows, err := tx.Query(ctx, `
		select slot.task_id, binding.repo, binding.number, coalesce(binding.original_repository_id, 0),
			coalesce(binding.original_pull_request_id, 0)
		from workflow_task_slots slot
		join workflow_task_pull_requests binding using (issue_key, task_key)
		where slot.issue_key = $1 and slot.task_key = any($2::text[]) and not slot.cancelled
		order by binding.repo, binding.number
	`, issue, keys)
	if err != nil {
		return nil, err
	}
	bound, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (originalPull, error) {
		var pull originalPull
		err := row.Scan(&pull.task, &pull.binding.repository, &pull.binding.number, &pull.binding.repositoryID, &pull.binding.id)
		return pull, err
	})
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
	type boundSubject struct {
		repo   string
		number int
	}
	boundSubjects := make(map[boundSubject]bool, len(bound))
	for _, pull := range bound {
		b := pull.binding
		boundSubjects[boundSubject{strings.ToLower(b.repository), b.number}] = true
		head, err := b.readHead(ctx, tx)
		if err != nil {
			return nil, err
		}
		if b.repositoryID == 0 || b.id == 0 {
			head, err = workflowstore.ReadTaskPullHead(ctx, tx, b.repository, b.number)
			if err != nil {
				return nil, err
			}
		}
		if !head.Ambiguous && head.Issue == issue && head.State == "open" {
			add(pull.task, report.ResultPullRequest{Repository: head.Repository, Number: b.number})
		}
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
		ref := workflow.RecordedResultPull(a)
		if ref == nil {
			continue
		}
		if ref.RepositoryID > 0 && ref.PullID > 0 {
			head, err := workflowstore.ReadTaskPullHeadByID(ctx, tx, ref.Repository, ref.Number, ref.RepositoryID, ref.PullID)
			if err != nil {
				return nil, err
			}
			if head.State == "open" && !head.Ambiguous && head.AttributionComplete && (head.Issue == issue || head.Issue == "") &&
				head.InRepository != nil && *head.InRepository {
				add(slot.ID, report.ResultPullRequest{Repository: head.Repository, Number: ref.Number})
			}
			continue
		}
		if boundSubjects[boundSubject{strings.ToLower(ref.Repository), ref.Number}] {
			continue
		}
		if pull := workflow.ReportedPull(a); pull != nil && pull.State == "open" && pull.HeadRepository != "" &&
			ref.MatchesIdentity(pull.RepositoryID, pull.PullID) {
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
