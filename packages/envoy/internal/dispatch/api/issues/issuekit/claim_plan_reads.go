package issuekit

import (
	"context"
	"encoding/json"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func ClaimPlanCurrentClause(issue string) string {
	return `not (` + core.LegionManagedIssueSQL(issue) + `) and ` + ClaimPlanHasNoLegionWorkflow(issue)
}

func ClaimPlanHasNoLegionWorkflow(issue string) string {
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

const ClaimPlanAttributes = `n.attributes->'` + graphstore.KindClaimPlan + `'`

const ClaimPlanRows = `
	from workflow_nodes n
	where n.kind = '` + graphstore.KindClaimPlan + `' and `

var CurrentClaimPlansStatement = `select n.id, ` + ClaimPlanAttributes + ClaimPlanRows + `n.id = any($1) and ` + ClaimPlanCurrentClause("n.id")

func ReadCurrentClaimPlan(ctx context.Context, q store.Queryer, issue string) (*workflowstore.ClaimPlan, error) {
	plans, err := ReadCurrentClaimPlans(ctx, q, []string{issue})
	return plans[issue], err
}

func ReadCurrentClaimPlans(ctx context.Context, q store.Queryer, issues []string) (map[string]*workflowstore.ClaimPlan, error) {
	rows, err := q.Query(ctx, CurrentClaimPlansStatement, issues)
	if err != nil {
		return nil, err
	}
	return ScanCurrentClaimPlans(rows)
}

func ScanCurrentClaimPlans(rows pgx.Rows) (map[string]*workflowstore.ClaimPlan, error) {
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
