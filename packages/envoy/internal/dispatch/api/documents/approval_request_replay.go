package documents

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

// ProjectKeptApprovalRequest is the kept answer of a route, less spec_form where the route is the approval request of
// v1 and its caller doesn't see every project. The member names the root of the document's tree and the documents that
// Dispatch cannot read; GET /artifacts/{id}/spec-form tells each caller what they see of these.
func (s *Server) ProjectKeptApprovalRequest(ctx context.Context, route core.ApiRoute, stored []byte) ([]byte, error) {
	if _, requests := route.Shape.Response.(approvalRequestResponse); !requests || !core.ViewerHidesRows(ctx) {
		return stored, nil
	}
	viewer, _ := core.ViewerFrom(ctx)
	if misses, err := core.MissesProject(ctx, s.Deps.Store.Pool, viewer); err != nil || !misses {
		return stored, err
	}
	var members map[string]json.RawMessage
	if err := json.Unmarshal(stored, &members); err != nil {
		return nil, fmt.Errorf("decode a kept approval request: %w", err)
	}
	if _, told := members["spec_form"]; !told {
		return stored, nil
	}
	delete(members, "spec_form")
	return contracts.EncodeInStoredOrder(stored, members)
}
