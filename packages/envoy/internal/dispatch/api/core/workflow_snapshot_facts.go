package core

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func WorkflowAdmissionEligible(open, handedOver bool, status string, blockedBy []string) bool {
	return open && handedOver && len(blockedBy) == 0 &&
		(status == "todo" || slices.Contains(model.IssueStatusesInFlight, status))
}

// ReadWorkflowAdmissionBlockers uses the selected workflow's rule for the same issue on both the
// snapshot read and the checked grant. The daemon starts the default task plan if no plan exists.
func ReadWorkflowAdmissionBlockers(ctx context.Context, q store.Queryer, issue string, plan *workflowstore.Plan) (held, closed []string, err error) {
	if plan == nil || len(plan.Tasks) == 0 || plan.TaskForm() {
		var closedBeforeCutover []string
		if err := q.QueryRow(ctx, store.TaskAdmissionBlockersQuery("$1"), issue).Scan(&held, &closed, &closedBeforeCutover); err != nil {
			return nil, nil, err
		}
		if len(closedBeforeCutover) != 0 {
			held = append(held, closedBeforeCutover...)
			slices.Sort(held)
		}
		return held, closed, nil
	}
	err = q.QueryRow(ctx, `select `+store.IssueUnmetBlockersOf("$1"), issue).Scan(&held)
	return held, nil, err
}

func checkIssueAdmission(ctx context.Context, q Queryer, call IssueWriteCall, issue model.Issue) error {
	if !call.Fields.CheckAdmission {
		return nil
	}
	if call.Fields.ExpectedSeq == nil {
		return InputErrorf("expected_sequence", apicode.StatusWriteInput, "expected_sequence is required to check issue admission")
	}
	if !call.Writer.ProvesProjectDaemon(issue.Project) {
		return Errorf(apicode.StatusWriteNotPermitted, "only the issue project's daemon can check admission for a slot")
	}
	plan, err := workflowstore.NewestPlan(ctx, q, issue.Key)
	if err != nil {
		return err
	}
	blockedBy, _, err := ReadWorkflowAdmissionBlockers(ctx, q, issue.Key, plan)
	if err != nil {
		return err
	}
	if !WorkflowAdmissionEligible(issue.ClosedAt == nil, carriesLegion(issue.Labels), issue.Status, blockedBy) {
		return Errorf(apicode.IssueChanged, "the issue no longer qualifies for admission")
	}
	return nil
}

// readAdmissionBlockerKeys answers the keys of the issues key is blocked by, the issues whose
// owner locks a checked admission write takes beside its own before checkIssueAdmission reads them.
func readAdmissionBlockerKeys(ctx context.Context, q Queryer, key string) ([]string, error) {
	rows, err := q.Query(ctx, `select target_key from issue_links where issue_key = $1 and kind = 'blocked_by' order by target_key`, key)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}
