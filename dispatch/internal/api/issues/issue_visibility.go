package issues

import (
	"context"
	"errors"

	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/workflowstore"
)

func otherIssueText(ctx context.Context, refused error) string {
	var other *workflowstore.OtherIssueError
	if errors.As(refused, &other) && !core.IssueKeySeen(ctx)(other.Issue) {
		return other.Naming("another issue")
	}
	return refused.Error()
}
