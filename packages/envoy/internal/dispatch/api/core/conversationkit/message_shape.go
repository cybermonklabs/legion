package conversationkit

import (
	"context"

	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"

	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

func AsMessageRoute(r *http.Request, shaped bool) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), core.MessageRouteKey{}, core.MessageRoute{Shaped: shaped}))
}

func OnMessageRoute(ctx context.Context) bool {
	_, ok := ctx.Value(core.MessageRouteKey{}).(core.MessageRoute)
	return ok
}

func AnswerPost(w http.ResponseWriter, r *http.Request, status int, value any) {
	if route, ok := core.MessageRouteOf(r); ok {
		trees := texttrees.Wanted(r)
		value = displaymodel.Reshaped(value, func(payload any) any { return route.Answer(payload, trees) })
	}
	core.WriteJSON(w, status, value)
}
