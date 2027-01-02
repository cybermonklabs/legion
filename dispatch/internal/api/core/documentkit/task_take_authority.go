package documentkit

import (
	"context"

	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
)

func requireTaskPlanWrite(ctx context.Context, q core.Queryer, writer core.IssueWriter, issue, project, planAttempt string) error {
	return core.RequireTaskPlanSelection(ctx, q, writer, issue, project, planAttempt, "")
}
