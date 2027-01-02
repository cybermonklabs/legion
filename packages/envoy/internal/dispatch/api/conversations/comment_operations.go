package conversations

import (
	"context"

	"github.com/sjawhar/envoy/dispatchops/comments"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

type commentHandlers struct{ running func() *core.Server }

// CommentOperations binds each operation on comments to its handler. server gives the running server, which a module has once it is
// mounted and no request comes before.
func CommentOperations(server func() *core.Server) []routing.Binding {
	handle := commentHandlers{server}
	return []routing.Binding{
		routing.Bind(comments.Post, handle.post, routing.Hooks{Reread: handle.repeatedPost}),
	}
}

func (h commentHandlers) server() *Server { return &Server{Server: h.running()} }

func (h commentHandlers) post(ctx context.Context, in *comments.PostInput) (*comments.PostAnswer, error) {
	request, _ := routing.RequestOf(ctx)
	callers := in.Callers()
	_, attempt := in.Members()["attempt"]
	posted, err := h.server().PostComment(ctx, CommentSent{
		CommentPost: in.Body, Attempt: attempt, Reader: commentReaderOf(request),
		Actor:  func() (model.Actor, error) { return asActor(callers.From(in.Body.Actor)) },
		Person: func() (model.Actor, error) { return asActor(callers.Person()) },
	})
	if err != nil {
		return nil, err
	}
	return &comments.PostAnswer{Body: posted}, nil
}

func (h commentHandlers) repeatedPost(ctx context.Context, request *routing.Request, id string, _ int, kept []byte) (any, error) {
	return h.server().RepeatedPost(ctx, commentReaderOf(request), id, kept)
}

func commentReaderOf(request *routing.Request) CommentReader {
	return CommentReader{Headers: request.Headers, Writer: request.Writer()}
}

func (reader CommentReader) trees() bool { return reader.Headers.Get(texttrees.Header) == "1" }

func asActor(actor any, err error) (model.Actor, error) {
	if err != nil {
		return model.Actor{}, err
	}
	return actor.(model.Actor), nil
}
