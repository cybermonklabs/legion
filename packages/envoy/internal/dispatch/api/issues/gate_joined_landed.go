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

func endChangedPlanApprovals(ctx context.Context, tx pgx.Tx, issue string, previous, selected *workflowstore.Plan) error {
	sameRun := previous.Generation == selected.Generation && previous.Group == selected.Group
	if sameRun && samePlanTaskStructure(previous.Tasks, selected.Tasks) {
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
	joins := func(plan *workflowstore.Plan, task workflowstore.PlanTask) bool {
		work, _ := plan.MergePlanTasks(task)
		return slices.ContainsFunc(work, func(input workflowstore.PlanTask) bool {
			return input.ID != task.ID && input.ProducesWork()
		})
	}
	var changed, joined []string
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
		if joins(previous, old) || next != nil && joins(selected, *next) {
			joined = append(joined, key)
		}
	}
	if len(changed) == 0 {
		return nil
	}
	_, err := tx.Exec(ctx, `
		with ended as (
			select distinct c.repository, c.pull_request, c.base_ref, c.base_sha, c.head_sha,
			  (select e.payload->>'merge' from events e
			   where e.issue_key = c.issue_key and e.type = $3
			     and lower(e.payload->>'repository') = c.repository
			     and e.payload @> jsonb_build_object('number', c.pull_request, 'base', c.base_ref, 'head', c.head_sha,
			       'state', 'merged', 'protected', true)
			   order by e.seq desc limit 1) as observed_merge
			from workflow_task_carried_heads c
			join workflow_run_reports r on r.id = c.receipt_id and r.issue_key = c.issue_key
			join workflow_task_attempts a on a.id = r.run_id and a.issue_key = c.issue_key
			where c.issue_key = $1 and not c.joined_withdrawn
			  and (c.joined_scopes is not null or c.carry_kept and a.task_key = any($4::text[])
			    and exists (select from pull_request_heads h
			      where lower(h.repo) = c.repository and h.number = c.pull_request and h.state = 'open'))
			  and c.landed_sha is null and a.task_key = any($2::text[])
		)
		update workflow_task_carried_heads c
		set joined_withdrawn = true, carry_kept = false,
		    joined_approvals = end_joined_approval(c.joined_approvals, statement_timestamp(), e.observed_merge)
		from ended e
		where c.issue_key = $1 and c.landed_sha is null and not c.joined_withdrawn
		  and (e.repository, e.pull_request, e.base_ref, e.base_sha, e.head_sha) =
		      (c.repository, c.pull_request, c.base_ref, c.base_sha, c.head_sha)`, issue, changed, delivery.FinalizedEventType, joined)
	return err
}
