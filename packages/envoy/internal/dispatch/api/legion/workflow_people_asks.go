package legion

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/legionkit"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/workflowstore"
)

func readWorkflowAsk(ctx context.Context, q core.Queryer, issue, id string) (workflowstore.WorkflowAsk, error) {
	asks, err := legionkit.WorkflowAsksOf(ctx, q, issue, &id)
	if err != nil {
		return workflowstore.WorkflowAsk{}, err
	}
	if len(asks) == 0 {
		return workflowstore.WorkflowAsk{}, pgx.ErrNoRows
	}
	return asks[0], nil
}
