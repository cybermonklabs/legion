package delivery

import (
	"context"

	apiMoveCore "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

func (s *Server) ReadIssueWorkflow(ctx context.Context, key string) (answer apiMoveCore.IssueWorkflowSnapshot, err error) {
	return s.ReadIssueWorkflowFor(ctx, key, nil)
}
