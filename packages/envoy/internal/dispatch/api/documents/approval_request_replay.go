package documents

import (
	"context"
	"fmt"
	"reflect"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

// KeptApprovalRequest is the answer of an approval request of v1, which alone has a spec_form.
var KeptApprovalRequest = reflect.TypeFor[approvalRequestResponse]()

// ProjectKeptApprovalRequest is the kept answer of an approval request of v1, less spec_form where its caller doesn't
// see every project. The member names the root of the document's tree and the documents that
// Dispatch cannot read; GET /artifacts/{id}/spec-form tells each caller what they see of these.
func (s *Server) ProjectKeptApprovalRequest(ctx context.Context, stored []byte) ([]byte, error) {
	if misses, err := core.CallerMissesProject(ctx, s.Deps.Store.Pool); err != nil || !misses {
		return stored, err
	}
	kept, err := contracts.WithoutMembers(stored, "spec_form")
	if err != nil {
		return nil, fmt.Errorf("decode a kept approval request: %w", err)
	}
	return kept, nil
}
