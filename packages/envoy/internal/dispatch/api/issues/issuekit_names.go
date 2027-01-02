package issues

import (
	"context"

	pgx "github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// These names go when their last user names them in issues/issuekit.
const (
	CheckResultsReadBound  = issuekit.CheckResultsReadBound
	DependencyConflictText = issuekit.DependencyConflictText
	claimPlanAttributes    = issuekit.ClaimPlanAttributes
	claimPlanRows          = issuekit.ClaimPlanRows
	goingWriteLegionRecord = issuekit.GoingWriteLegionRecord
	issueKeyQuery          = issuekit.IssueKeyQuery
)

var (
	GraphMovedRefusal          = issuekit.GraphMovedRefusal
	currentClaimPlansStatement = issuekit.CurrentClaimPlansStatement
)

func AppendNativeStepTasks(tasks []model.StepTask, native []model.StepRecord) []model.StepTask {
	return issuekit.AppendNativeStepTasks(tasks, native)
}

func IssueStepTasks(issue string, plans []workflowstore.MadePlan, steps []workflowstore.StepRead) model.IssueSteps {
	return issuekit.IssueStepTasks(issue, plans, steps)
}

func RedactVisiblePlanVersions(ctx context.Context, q store.Queryer, versions []workflowstore.MadePlan) error {
	return issuekit.RedactVisiblePlanVersions(ctx, q, versions)
}

func TextsForViewer[T any](ctx context.Context, everyRow T, limited T) (T, []any) {
	return issuekit.TextsForViewer[T](ctx, everyRow, limited)
}

func claimPlanHasNoLegionWorkflow(issue string) string {
	return issuekit.ClaimPlanHasNoLegionWorkflow(issue)
}

func issueStepFacts(ctx context.Context, q store.Queryer, key string, includeDoneAt bool) (issuekit.IssueStepsFacts, error) {
	return issuekit.IssueStepFacts(ctx, q, key, includeDoneAt)
}

func lockFoundIssueAndRead(ctx context.Context, tx pgx.Tx, key string, read string, dest ...any) error {
	return issuekit.LockFoundIssueAndRead(ctx, tx, key, read, dest...)
}

func planBlockBody(markdown string, block model.ArtifactBlock) string {
	return issuekit.PlanBlockBody(markdown, block)
}

func readCurrentClaimPlan(ctx context.Context, q store.Queryer, issue string) (*workflowstore.ClaimPlan, error) {
	return issuekit.ReadCurrentClaimPlan(ctx, q, issue)
}

func readCurrentClaimPlans(ctx context.Context, q store.Queryer, issues []string) (map[string]*workflowstore.ClaimPlan, error) {
	return issuekit.ReadCurrentClaimPlans(ctx, q, issues)
}

func scanCurrentClaimPlans(rows pgx.Rows) (map[string]*workflowstore.ClaimPlan, error) {
	return issuekit.ScanCurrentClaimPlans(rows)
}
