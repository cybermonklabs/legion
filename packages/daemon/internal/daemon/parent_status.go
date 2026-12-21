package daemon

import (
	"context"

	"github.com/sjawhar/legion/daemon/internal/phase"
)

func (r *outbox) canWriteOrdinaryPhaseStatus(ctx context.Context, key string) (bool, error) {
	issue, err := r.recordedIssue(ctx, key)
	if err != nil || issue == nil {
		return issue == nil && err == nil, err
	}
	if issue.Phase == phase.Done {
		return false, nil
	}
	if issue.Phase != phase.Verifying {
		return true, nil
	}
	children, err := r.dispatch.IssueChildren(ctx, key)
	if err != nil {
		return false, err
	}
	return len(children) == 0, nil
}
