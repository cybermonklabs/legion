package conversations

import (
	"context"

	"github.com/sjawhar/envoy/dispatchops/deliveries"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// DeliveryOperations binds the operations on deliveries to the server that running gives.
func DeliveryOperations(running func() *core.Server) []routing.Binding {
	server := func() *Server { return &Server{Server: running()} }
	return []routing.Binding{
		routing.Bind(deliveries.SendAgain, func(ctx context.Context, in *deliveries.SendAgainInput) (*deliveries.SendAgainAnswer, error) {
			return server().sendDeliveryAgain(ctx, in)
		}, routing.Hooks{AuthorizeStoredSuccess: func(ctx context.Context, request *routing.Request, kept []byte) ([]byte, error) {
			return server().repeatedRetry(ctx, request, kept)
		}}),
		routing.Bind(deliveries.Change, func(ctx context.Context, in *deliveries.ChangeInput) (*deliveries.ChangeAnswer, error) {
			return server().changeDelivery(ctx, in)
		}, routing.Hooks{AuthorizeStoredSuccess: func(ctx context.Context, request *routing.Request, kept []byte) ([]byte, error) {
			return server().repeatedChange(ctx, request, kept)
		}}),
	}
}

func actingWriter(callers routing.Callers, supplied *model.Actor) (model.Actor, error) {
	actor, err := callers.From(supplied)
	if err != nil {
		return model.Actor{}, err
	}
	return actor.(model.Actor), nil
}
