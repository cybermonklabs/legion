package daemon

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

const approvalHeld = "waits on Dispatch's approval fact"

type workflowReader interface {
	WorkflowSnapshot(context.Context, string) (dispatch.WorkflowSnapshot, error)
}

func approvalStands(basis *dispatch.WorkflowApprovalBasis) bool {
	return basis != nil && (!basis.Required || basis.Approved)
}

func (r *outbox) approvalHoldsStart(ctx context.Context, issue record.Issue, payload record.SuperviseRequest, run record.Run) error {
	implements, err := r.startImplements(ctx, issue, payload, run)
	if err != nil || !implements {
		return err
	}
	start := fmt.Sprintf("the start of %s's %s, an implementation,", issue.Key, payload.Role)
	reader, ok := r.dispatch.(workflowReader)
	if !ok {
		return fmt.Errorf("%s needs Dispatch's approval fact, and the outbox's Dispatch client reads no workflow", start)
	}
	snapshot, err := reader.WorkflowSnapshot(ctx, issue.Key)
	if err != nil {
		return fmt.Errorf("%s needs Dispatch's approval fact, which it could not read: %w", start, err)
	}
	if snapshot.Issue != issue.Key {
		return fmt.Errorf("%s needs Dispatch's approval fact, and Dispatch answered the workflow of %s", start, snapshot.Issue)
	}
	basis := snapshot.Approval
	switch {
	case basis == nil:
		return wait.Errorf("%s %s: the workflow at revision %d does not state whether Dispatch requires approval",
			start, approvalHeld, snapshot.Revision)
	case !approvalStands(basis):
		cited := "no document"
		if len(basis.Cited) > 0 {
			names := make([]string, 0, len(basis.Cited))
			for _, input := range basis.Cited {
				names = append(names, fmt.Sprintf("%s version %d", input.ArtifactID, input.Version))
			}
			cited = strings.Join(names, ", ")
		}
		return wait.Errorf("%s %s: approval revision %d shows no approval of the requirements and verification it cites (%s)",
			start, approvalHeld, basis.Revision, cited)
	}
	return nil
}

// startImplements holds a step of a role nothing defines and whose type its plan leaves out as an
// implementation, as the task engine does: its launch takes the type from the repository's role file.
func (r *outbox) startImplements(ctx context.Context, issue record.Issue, payload record.SuperviseRequest, run record.Run) (bool, error) {
	if payload.Phase == "" || payload.Entry == 0 || payload.ResendEntry || run.Ref.Kind() != record.PlaceStep {
		return false, nil
	}
	var stored *record.StoredPlan
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		stored, err = r.records.Plan(ctx, tx, issue.Key, run.Ref.Generation())
		return err
	}); err != nil {
		return false, fmt.Errorf("read the step of %s's %s that Dispatch's approval may hold: %w", issue.Key, payload.Role, err)
	}
	place := run.Ref.Place()
	var step record.PlanStep
	found := false
	if stored != nil {
		step, found = record.StepAt(stored.Steps[place.Task], place.TaskPlace())
	}
	switch {
	case !found:
		return payload.Role == claim.RoleImplementer, nil
	case step.Role == string(claim.RoleImplementer) || step.Type == stepplan.TypeImplementation:
		return true, nil
	}
	planned := slices.ContainsFunc(stored.Roles, func(role record.PlanRole) bool { return role.Role == step.Role })
	return step.Type == "" && !planned && !stepplan.IsLegionName(step.Role), nil
}
