package delivery

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
)

func (s *Server) ReadIssueWorkflow(ctx context.Context, key string) (answer legionkit.IssueWorkflowSnapshot, err error) {
	return legionkit.Of(s.Server).ReadIssueWorkflowFor(ctx, key, nil)
}
