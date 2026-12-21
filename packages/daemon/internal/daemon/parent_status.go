package daemon

import (
	"context"

	"github.com/sjawhar/legion/daemon/internal/phase"
)

func (r *outbox) phaseStatusAllowed(ctx context.Context, row record.OutboxRow) (bool, error) {
	issue, err := r.recordedIssue(ctx, row.Issue)
	if err != nil || issue == nil {
		return issue == nil && err == nil, err
	}
	if issue.Phase == phase.Done {
		return false, nil
	}
	if issue.Phase != phase.Verifying {
		return true, nil
	}
	children, err := r.dispatch.IssueChildren(ctx, row.Issue)
	if err != nil {
		return false, err
	}
	// A verifying parent's next status comes from its close, not the phase.
	return len(children) == 0, nil
}
