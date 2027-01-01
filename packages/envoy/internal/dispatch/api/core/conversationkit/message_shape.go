package conversationkit

import (
	"context"

	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"

	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

func AsMessageRoute(r *http.Request, shaped bool) *http.Request {
	return r.WithContext(asMessageRoute(r.Context(), core.MessageRoute{Shaped: shaped}))
}

func asMessageRoute(ctx context.Context, route core.MessageRoute) context.Context {
	return context.WithValue(ctx, core.MessageRouteKey{}, route)
}

// JudgeOnMessageRoute is what judge, a check of a comment write, says for a message route that makes
// the write: judged with the rules of such a route, and with the codes the route answers.
func JudgeOnMessageRoute(ctx context.Context, judge func(ctx context.Context) (*core.RuleAtCall, error)) (*core.RuleAtCall, error) {
	atCall, err := judge(asMessageRoute(ctx, core.MessageRoute{Shaped: true}))
	if atCall != nil {
		atCall = core.RuleAtCallOf(core.MessageCodeOf(atCall.Code), atCall.Detail)
	}
	return atCall, core.MessageRouteRefusal(err)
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
