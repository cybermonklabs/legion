package issues

import (
	"context"
	"errors"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func otherIssueText(ctx context.Context, refused error) string {
	var other *workflowstore.OtherIssueError
	if errors.As(refused, &other) && !core.IssueKeySeen(ctx)(other.Issue) {
		return other.Naming("another issue")
	}
	return refused.Error()
}
