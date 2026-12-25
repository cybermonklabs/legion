package daemon

import (
	"context"
	"fmt"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

type workflowReader interface {
	WorkflowSnapshot(context.Context, string) (dispatch.WorkflowSnapshot, error)
}

func approvalStands(basis *dispatch.WorkflowApprovalBasis) bool {
	return basis != nil && (!basis.Required || basis.Approved)
}

func (r *outbox) approvalHoldsStart(ctx context.Context, issue record.Issue, payload record.SuperviseRequest, roleRun record.Run) error {
	if !firstPhaseStart(payload, roleRun) {
		return nil
	}
	reader, ok := r.dispatch.(workflowReader)
	if !ok {
		return fmt.Errorf("the first phase of %s waits on Dispatch's approval fact, and the outbox's Dispatch client reads no workflow", issue.Key)
	}
	snapshot, err := reader.WorkflowSnapshot(ctx, issue.Key)
	if err != nil {
		return fmt.Errorf("the first phase of %s waits on Dispatch's approval fact, which it could not read: %w", issue.Key, err)
	}
	if snapshot.Issue != issue.Key {
		return fmt.Errorf("the first phase of %s waits on Dispatch's approval fact, and Dispatch answered the workflow of %s", issue.Key, snapshot.Issue)
	}
	basis := snapshot.Approval
	switch {
	case basis == nil:
		return wait.Errorf("the first phase of %s waits for Dispatch to state whether it requires approval; the workflow at revision %d states nothing",
			issue.Key, snapshot.Revision)
	case !approvalStands(basis):
		cited := "no document"
		if len(basis.Cited) > 0 {
			names := make([]string, 0, len(basis.Cited))
			for _, input := range basis.Cited {
				names = append(names, fmt.Sprintf("%s version %d", input.ArtifactID, input.Version))
			}
			cited = strings.Join(names, ", ")
		}
		return wait.Errorf("the first phase of %s waits for Dispatch to show the approval it requires of the requirements and verification it cites (%s); approval revision %d shows none",
			issue.Key, cited, basis.Revision)
	}
	return nil
}

func firstPhaseStart(payload record.SuperviseRequest, run record.Run) bool {
	if payload.Phase == "" || payload.Entry == 0 || payload.ResendEntry {
		return false
	}
	return run.Entry.Entry == payload.Entry && run.Entry.From == phase.Admitted
}
