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
	core.WriteJSON(w, status, PostAnswer(r, value))
}

// PostAnswer is value as the route of r answers it: a message route gives a post in the shape of a message.
func PostAnswer(r *http.Request, value any) any {
	route, ok := core.MessageRouteOf(r)
	if !ok {
		return value
	}
	trees := texttrees.Wanted(r)
	return displaymodel.Reshaped(value, func(payload any) any { return route.Answer(payload, trees) })
}
