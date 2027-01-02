package issues

import (
	"context"
	"encoding/json"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func claimPlanCurrentClause(issue string) string {
	return `not (` + core.LegionManagedIssueSQL(issue) + `) and ` + claimPlanHasNoLegionWorkflow(issue)
}

func claimPlanHasNoLegionWorkflow(issue string) string {
	return `not exists (
			select 1 from workflow_task_slots s
			where s.issue_key = ` + issue + ` and s.task_key = '` + workflowstore.PlanningTaskKey + `'
		)
		and not exists (
			select 1 from workflow_tuples t join workflow_nodes p on p.kind = t.from_kind and p.id = t.from_id
			where t.to_kind = '` + workflowstore.KindIssue + `' and t.to_id = ` + issue + `
				and t.kind = '` + workflowstore.RelationPartOf + `' and t.from_kind = '` + workflowstore.KindPlan + `' and t.asserted
		)`
}

func claimPlanCanBeCurrent(ctx context.Context, q store.Queryer, issue string) (bool, error) {
	var current bool
	err := q.QueryRow(ctx, claimPlanCanBeCurrentStatement, issue).Scan(&current)
	return current, err
}

var claimPlanCanBeCurrentStatement = `select ` + claimPlanCurrentClause("$1")

const claimPlanAttributes = `n.attributes->'` + graphstore.KindClaimPlan + `'`

const claimPlanRows = `
	from workflow_nodes n
	where n.kind = '` + graphstore.KindClaimPlan + `' and `

var currentClaimPlansStatement = `select n.id, ` + claimPlanAttributes + claimPlanRows + `n.id = any($1) and ` + claimPlanCurrentClause("n.id")

func CurrentClaimPlanAttributesSQL(issueKey, legionManaged string) string {
	return `case when not (` + legionManaged + `) then (
		select case when ` + claimPlanHasNoLegionWorkflow("n.id") + ` then ` + claimPlanAttributes + ` end` +
		claimPlanRows + `n.id = ` + issueKey + `
	) end`
}

func readCurrentClaimPlan(ctx context.Context, q store.Queryer, issue string) (*workflowstore.ClaimPlan, error) {
	plans, err := readCurrentClaimPlans(ctx, q, []string{issue})
	return plans[issue], err
}

func readCurrentClaimPlans(ctx context.Context, q store.Queryer, issues []string) (map[string]*workflowstore.ClaimPlan, error) {
	rows, err := q.Query(ctx, currentClaimPlansStatement, issues)
	if err != nil {
		return nil, err
	}
	return scanCurrentClaimPlans(rows)
}

func scanCurrentClaimPlans(rows pgx.Rows) (map[string]*workflowstore.ClaimPlan, error) {
	defer rows.Close()
	plans := make(map[string]*workflowstore.ClaimPlan)
	for rows.Next() {
		var key string
		var raw []byte
		if err := rows.Scan(&key, &raw); err != nil {
			return nil, err
		}
		var plan workflowstore.ClaimPlan
		if err := json.Unmarshal(raw, &plan); err != nil {
			return nil, err
		}
		plans[key] = &plan
	}
	return plans, rows.Err()
}

func queueClaimProgress(batch *pgx.Batch, issue string, progress *model.IssueProgressV2) {
	batch.Queue(currentClaimPlansStatement, []string{issue}).Query(func(rows pgx.Rows) error {
		plans, err := scanCurrentClaimPlans(rows)
		if plan := plans[issue]; plan != nil {
			progress.ClaimSteps = new(plan.StepProgress())
		}
		return err
	})
}
