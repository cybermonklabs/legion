package documents

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// AnswersApprovalRequest reports whether a route of this shape is the approval request.
func AnswersApprovalRequest(shape core.RouteShape) bool {
	switch shape.Response.(type) {
	case approvalRequestResponse, ApprovalRequestV2:
		return true
	}
	return false
}

// ProjectKeptApprovalRequest is the kept answer of the approval request, less spec_form where its caller doesn't see
// every project. The member names the root of the document's tree and the documents that Dispatch cannot read;
// GET /artifacts/{id}/spec-form tells each caller what they see of these.
func ProjectKeptApprovalRequest(ctx context.Context, q store.Queryer, stored []byte) ([]byte, error) {
	if misses, err := core.CallerMissesProject(ctx, q); err != nil || !misses {
		return stored, err
	}
	kept, err := contracts.WithoutMembers(stored, "spec_form")
	if err != nil {
		return nil, fmt.Errorf("decode a kept approval request: %w", err)
	}
	return kept, nil
}
