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
	workflow, err := workflowstore.ReadTaskWorkflow(ctx, tx, issue)
	if err != nil {
		return nil, err
	}
	type obsoletePull struct {
		task string
		ref  workflowstore.PullReference
	}
	seen := make(map[report.ResultPullRequest]bool, len(bound))
	var obsolete []obsoletePull
	add := func(task string, pull report.ResultPullRequest) {
		pull.Repository = strings.ToLower(pull.Repository)
		if seen[pull] {
			return
		}
		seen[pull] = true
		obsolete = append(obsolete, obsoletePull{task: task, ref: workflowstore.PullReference{Repository: pull.Repository, Number: pull.Number}})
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
	if len(obsolete) == 0 {
		return nil, nil
	}
	architect, err := core.CurrentTaskArchitect(ctx, tx, issue)
	if err != nil || architect == "" {
		return nil, err
	}
	pulls := make([]workflowstore.PullReference, len(obsolete))
	for index, pull := range obsolete {
		pulls[index] = pull.ref
	}
	sight, err := legionkit.ReadNoticeSight(ctx, tx, workflow, pulls...)()
	if err != nil {
		return nil, err
	}
	notices := make([]legionkit.TaskNoticeMessage, len(obsolete))
	for index, pull := range obsolete {
		left := "Its pull request is still open on GitHub for its owner to close. " +
			"Dispatch does not name it here, because not everyone who can read this issue may see it."
		if sight.Names(pull.ref) {
			left = fmt.Sprintf("Its obsolete pull request https://github.com/%s/pull/%d is still open for its owner to close.", pull.ref.Repository, pull.ref.Number)
		}
		notices[index] = legionkit.TaskNoticeMessage{Session: architect, Body: fmt.Sprintf("Task `%s` was cancelled. %s Reason: %s", pull.task, left, reasons[pull.task])}
	}
	return notices, nil
}
