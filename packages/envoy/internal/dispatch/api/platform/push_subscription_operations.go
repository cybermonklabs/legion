package platform

import (
	"context"

	"github.com/sjawhar/envoy/dispatchops/pushsubscriptions"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// PushSubscriptionOperations binds the operations on a browser's push subscriptions to handlers that run on
// the server that server answers.
func PushSubscriptionOperations(server func() *core.Server) []routing.Binding {
	handle := pushSubscriptionHandlers{server}
	return []routing.Binding{
		routing.Bind(pushsubscriptions.Create, handle.create, routing.Hooks{}),
		routing.Bind(pushsubscriptions.End, handle.end, routing.Hooks{}),
	}
}

type pushSubscriptionHandlers struct{ server func() *core.Server }

func (h pushSubscriptionHandlers) create(ctx context.Context, in *pushsubscriptions.CreateInput) (*pushsubscriptions.CreateAnswer, error) {
	request, _ := routing.RequestOf(ctx)
	made, err := (&Server{Server: h.server()}).postPushSubscription(ctx, in.Callers(), request.Headers, in.Body)
	if err != nil {
		return nil, err
	}
	return &pushsubscriptions.CreateAnswer{Body: made}, nil
}

func (h pushSubscriptionHandlers) end(ctx context.Context, in *pushsubscriptions.EndInput) (*pushsubscriptions.EndAnswer, error) {
	if err := (&Server{Server: h.server()}).deletePushSubscription(ctx, in.Callers(), in.ID); err != nil {
		return nil, err
	}
	return &pushsubscriptions.EndAnswer{}, nil
}
