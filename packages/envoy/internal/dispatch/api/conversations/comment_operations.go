package conversations

import (
	"github.com/sjawhar/envoy/dispatchops/comments"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type commentHandlers struct{ running func() *core.Server }

// CommentOperations binds each operation on comments to its handler. server gives the running server, which a module has once it is
// mounted and no request comes before.
func CommentOperations(server func() *core.Server) []routing.Binding {
	handle := commentHandlers{server}
	return []routing.Binding{
		routing.Bind(comments.List, handle.list, routing.Hooks{}),
	}
}

func (h commentHandlers) server() *Server { return &Server{Server: h.running()} }
