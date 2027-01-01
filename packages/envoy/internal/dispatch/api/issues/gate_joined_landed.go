package issues

import (
	"context"

	"reflect"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func readCarriedPlanWorkflow(ctx context.Context, tx pgx.Tx, issue string, previous *workflowstore.Plan) (*workflowstore.TaskWorkflow, error) {
	if !previous.TaskForm() {
		return nil, nil
	}
	var carried bool
	if err := tx.QueryRow(ctx, `select exists (select from workflow_task_carried_heads
		where issue_key = $1 and not joined_withdrawn and landed_sha is null and (joined_scopes is not null or carry_kept))`,
		issue).Scan(&carried); err != nil || !carried {
		return nil, err
	}
	return workflowstore.ReadTaskWorkflow(ctx, tx, issue)
}

func endChangedPlanApprovals(ctx context.Context, tx pgx.Tx, issue string, previous, selected *workflowstore.Plan, carried *workflowstore.TaskWorkflow) error {
	sameRun := previous.Generation == selected.Generation && previous.Group == selected.Group
	if carried == nil || sameRun && samePlanTaskStructure(previous.Tasks, selected.Tasks) {
		return nil
	}
	sameTasks := func(old, next []workflowstore.PlanTask) bool {
		byKey := func(a, b workflowstore.PlanTask) int { return strings.Compare(a.TaskKey(), b.TaskKey()) }
		slices.SortFunc(old, byKey)
		slices.SortFunc(next, byKey)
		return slices.EqualFunc(old, next, func(a, b workflowstore.PlanTask) bool {
			return a.TaskKey() == b.TaskKey() && a.ID == b.ID && a.Role == b.Role && a.Type == b.Type &&
				a.Repository == b.Repository && a.PullRequest == b.PullRequest && a.ChildIssue == b.ChildIssue &&
				slices.Equal(a.Attests, b.Attests) && stringSlicePointersEqual(a.Needs, b.Needs) &&
				reflect.DeepEqual(a.QualifiedNeeds, b.QualifiedNeeds) &&
				previous.SeparatelyMerges(a) == selected.SeparatelyMerges(b)
		})
	}
	var changed []string
	for _, old := range previous.Tasks {
		if !previous.SeparatelyMerges(old) {
			continue
		}
		key := old.TaskKey()
		next := selected.TaskByKey(key)
		if sameRun && next != nil && selected.SeparatelyMerges(*next) {
			oldWork, oldChecks := previous.MergePlanTasks(old)
			nextWork, nextChecks := selected.MergePlanTasks(*next)
			if sameTasks(oldWork, nextWork) && sameTasks(oldChecks, nextChecks) {
				continue
			}
		}
		changed = append(changed, key)
	}
	attesting := func(plan *workflowstore.Plan, id string) []workflowstore.PlanTask {
		var checks []workflowstore.PlanTask
		for _, task := range plan.Tasks {
			if task.Checking() && slices.Contains(task.Attests, id) {
				checks = append(checks, task)
			}
		}
		return checks
	}
	contributionChanged := func(key string) bool {
		old, next := previous.TaskByKey(key), selected.TaskByKey(key)
		return !sameRun || old == nil || next == nil || !sameTasks([]workflowstore.PlanTask{*old}, []workflowstore.PlanTask{*next}) ||
			!sameTasks(attesting(previous, old.ID), attesting(selected, next.ID))
	}
	selectedContributors := func(source *workflowstore.TaskAttempt) map[string]*workflowstore.TaskAttempt {
		contributors := make(map[string]*workflowstore.TaskAttempt)
		var collect func(*workflowstore.TaskAttempt)
		collect = func(attempt *workflowstore.TaskAttempt) {
			if _, seen := contributors[attempt.TaskKey]; seen {
				return
			}
			contributors[attempt.TaskKey] = attempt
			for _, edge := range attempt.Inputs {
				input := carried.Attempt(edge.Attempt)
				if input == nil || input.Delivered {
					continue
				}
				task := workflowstore.PlanTask(input.Definition)
				if next := selected.TaskByKey(input.TaskKey); next != nil {
					task = *next
				}
				if task.ProducesWork() && !selected.SeparatelyMerges(task) {
					collect(input)
				}
			}
		}
		collect(source)
		return contributors
	}
	type carriedReceipt struct {
		Receipt string
		Run     string
		Task    string
	}
	rows, err := tx.Query(ctx, `
		select distinct c.receipt_id::text, r.run_id::text, a.task_key
		from workflow_task_carried_heads c
		join workflow_run_reports r on r.id = c.receipt_id and r.issue_key = c.issue_key
		join workflow_task_attempts a on a.id = r.run_id and a.issue_key = c.issue_key
		where c.issue_key = $1 and not c.joined_withdrawn and c.landed_sha is null
		  and (c.joined_scopes is not null or c.carry_kept)`, issue)
	if err != nil {
		return err
	}
	receipts, err := pgx.CollectRows(rows, pgx.RowToStructByPos[carriedReceipt])
	if err != nil {
		return err
	}
	var scoped, joined []string
	for _, row := range receipts {
		affected := slices.Contains(changed, row.Task)
		var contributors map[string]*workflowstore.TaskAttempt
		if source := carried.Attempt(row.Run); source != nil {
			contributors = carried.MergeContributors(source)
			for key, input := range selectedContributors(source) {
				contributors[key] = input
			}
			for key, input := range contributors {
				affected = affected || input != source && contributionChanged(key)
			}
		}
		if !affected {
			continue
		}
		scoped = append(scoped, row.Receipt)
		if len(contributors) > 1 {
			joined = append(joined, row.Receipt)
		}
	}
	if len(scoped) == 0 {
		return nil
	}
	_, err = tx.Exec(ctx, `
		with ended as (
			select distinct c.repository, c.pull_request, c.base_ref, c.base_sha, c.head_sha,
			  (select e.payload->>'merge' from events e
			   where e.issue_key = c.issue_key and e.type = $3
			     and lower(e.payload->>'repository') = c.repository
			     and e.payload @> jsonb_build_object('number', c.pull_request, 'base', c.base_ref, 'head', c.head_sha,
			       'state', 'merged', 'protected', true)
			   order by e.seq desc limit 1) as observed_merge
			from workflow_task_carried_heads c
			where c.issue_key = $1 and not c.joined_withdrawn and c.landed_sha is null
			  and (c.joined_scopes is not null and c.receipt_id = any($2::uuid[])
			    or c.carry_kept and c.receipt_id = any($4::uuid[])
			    and exists (select from pull_request_heads h
			      where lower(h.repo) = c.repository and h.number = c.pull_request and h.state = 'open'))
		)
		update workflow_task_carried_heads c
		set joined_withdrawn = true, carry_kept = false,
		    joined_approvals = end_joined_approval(c.joined_approvals, statement_timestamp(), e.observed_merge)
		from ended e
		where c.issue_key = $1 and c.landed_sha is null and not c.joined_withdrawn
		  and (e.repository, e.pull_request, e.base_ref, e.base_sha, e.head_sha) =
		      (c.repository, c.pull_request, c.base_ref, c.base_sha, c.head_sha)`, issue, scoped, delivery.FinalizedEventType, joined)
	return err
}
