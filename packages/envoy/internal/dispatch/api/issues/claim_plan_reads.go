package issues

import (
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func CurrentClaimPlanAttributesSQL(issueKey, legionManaged string) string {
	return `case when not (` + legionManaged + `) then (
		select case when ` + claimPlanHasNoLegionWorkflow("n.id") + ` then ` + claimPlanAttributes + ` end` +
		claimPlanRows + `n.id = ` + issueKey + `
	) end`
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
