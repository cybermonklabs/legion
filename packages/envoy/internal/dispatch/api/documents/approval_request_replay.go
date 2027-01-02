package documents

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/dispatchops/approvals"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

// ProjectKeptApprovalRequest is the kept answer of a route, less spec_form where the route is the approval request and
// its caller doesn't see every project. The member names the root of the document's tree and the documents that
// Dispatch cannot read; GET /artifacts/{id}/spec-form tells each caller what they see of these.
func (s *Server) ProjectKeptApprovalRequest(ctx context.Context, route core.ApiRoute, stored []byte) ([]byte, error) {
	switch route.Shape.Response.(type) {
	case approvalRequestResponse, approvals.ApprovalRequestV2:
	default:
		return stored, nil
	}
	if misses, err := core.CallerMissesProject(ctx, s.Deps.Store.Pool); err != nil || !misses {
		return stored, err
	}
	kept, err := contracts.WithoutMembers(stored, "spec_form")
	if err != nil {
		return nil, fmt.Errorf("decode a kept approval request: %w", err)
	}
	return kept, nil
}
