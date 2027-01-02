package conversations

import (
	"context"

	"github.com/sjawhar/envoy/dispatchops/comments"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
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
		routing.Bind(comments.Decide, handle.decide, routing.Hooks{
			Project: handle.project, ID: handle.wholeID, AuthorizeStoredSuccess: handle.repeatedDecision,
		}),
	}
}

func (h commentHandlers) server() *Server { return &Server{Server: h.running()} }

func (h commentHandlers) decide(ctx context.Context, in *comments.DecideInput) (*comments.DecideAnswer, error) {
	request, _ := routing.RequestOf(ctx)
	decided, err := h.server().DecideSuggestion(ctx, SuggestionDecision{
		Comment: in.ID, Decision: in.Body.Decision, Read: in.Body.Precondition,
		Actor: correctingActor(in.Callers(), in.Body.Actor), Trees: texttrees.WantedBy(request.Headers),
	})
	if err != nil {
		return nil, err
	}
	return &comments.DecideAnswer{Body: decided}, nil
}

func (h commentHandlers) repeatedDecision(ctx context.Context, request *routing.Request, kept []byte) ([]byte, error) {
	return h.server().RepeatedDecision(ctx, request.PathValue("id"), texttrees.WantedBy(request.Headers), kept)
}

func (h commentHandlers) project(ctx context.Context, path routing.PathValues) (project string, private bool, err error) {
	s := h.server()
	return s.ProjectOfComment(ctx, s.Database(), path)
}

func (h commentHandlers) wholeID(ctx context.Context, viewer any, _ routing.PathValues, _, prefix string) (string, error) {
	return h.server().CommentOfPrefix(ctx, viewer.(model.Viewer), prefix)
}

func correctingActor(callers routing.Callers, supplied *model.Actor) func() (model.Actor, error) {
	return func() (model.Actor, error) {
		caller, _, err := callers.Admitted()
		if err != nil {
			return model.Actor{}, err
		}
		if conversationkit.CorrectionActsAsPerson(caller.(model.Actor), supplied) {
			return asActor(callers.Person())
		}
		return asActor(callers.From(supplied))
	}
}

func asActor(actor any, err error) (model.Actor, error) {
	if err != nil {
		return model.Actor{}, err
	}
	return actor.(model.Actor), nil
}
