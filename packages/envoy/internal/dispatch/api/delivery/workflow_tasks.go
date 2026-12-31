package delivery

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func (s *Server) ReadIssueWorkflow(ctx context.Context, key string) (answer core.IssueWorkflowSnapshot, err error) {
	return s.ReadIssueWorkflowFor(ctx, key, nil)
}
