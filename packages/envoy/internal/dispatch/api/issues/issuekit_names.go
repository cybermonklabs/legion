package issues

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
)

// These names go when their last user names them in issues/issuekit.
type (
	issueRoleHolder = issuekit.IssueRoleHolder
)

const (
	CheckResultsReadBound = issuekit.CheckResultsReadBound
	assigneeQuery         = issuekit.AssigneeQuery
	issueKeyQuery         = issuekit.IssueKeyQuery
)

func TextsForViewer[T any](ctx context.Context, everyRow T, limited T) (T, []any) {
	return issuekit.TextsForViewer[T](ctx, everyRow, limited)
}
