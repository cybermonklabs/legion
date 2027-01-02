package legion

import (
	"context"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchops/handoffs"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// HandoffOperations binds the read of one handoff to a handler that runs on the server that server answers.
func HandoffOperations(server func() *core.Server) []routing.Binding {
	return []routing.Binding{routing.Bind(handoffs.ReadOne, func(ctx context.Context, in *handoffs.ReadOneInput) (*handoffs.ReadOneOutput, error) {
		missing := "handoff " + in.ID + " not found"
		if _, err := uuid.Parse(in.ID); err != nil {
			return nil, core.Errorf(apicode.HandoffNotFound, "%s", missing)
		}
		statement, args := core.HeldStatement(ctx, handoffByIDQuery, seenHandoffByIDQuery, in.ID)
		read, err := legionkit.Of(server()).ReadHandoff(ctx, in.Trees == "1", missing, statement, args...)
		if err != nil {
			return nil, err
		}
		return &handoffs.ReadOneOutput{Body: handoffs.Handoff(read)}, nil
	}, routing.Hooks{})}
}
