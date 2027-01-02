package access

import (
	"context"

	"github.com/sjawhar/envoy/dispatchops/knownsessions"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// KnownSessionOperations binds the read of the sessions that Dispatch holds a record of to a handler
// that runs on the server that server answers.
func KnownSessionOperations(server func() *core.Server) []routing.Binding {
	return []routing.Binding{
		routing.Bind(knownsessions.List, knownSessionHandlers{server}.list, routing.Hooks{}),
	}
}

type knownSessionHandlers struct{ server func() *core.Server }

func (h knownSessionHandlers) list(ctx context.Context, in *knownsessions.ListInput) (*knownsessions.ListAnswer, error) {
	request, _ := routing.RequestOf(ctx)
	sessions, err := (&Server{Server: h.server()}).seenKnownSessionsOf(ctx, request.Writer(), in.ID)
	if err != nil {
		return nil, err
	}
	return &knownsessions.ListAnswer{Body: routing.PageOf(sessions, routing.PageQuery{Limit: in.Limit, Offset: in.Offset})}, nil
}
