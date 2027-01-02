// Package conversationhandlers handles the conversations module's operations (package
// conversationops).
package conversationhandlers

import (
	"context"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations/conversationops"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

// Server is what the handlers and the hooks call on the running server.
type Server interface {
	DecideSuggestion(ctx context.Context, sent conversations.SuggestionDecision) (displaymodel.DecidedComment, error)
	RepeatedDecision(ctx context.Context, id string, trees bool, kept []byte) ([]byte, error)
	CommentProject(ctx context.Context, path routing.PathValues) (project string, private bool, err error)
	CommentOfPrefix(ctx context.Context, viewer model.Viewer, prefix string) (id string, err error)
}

type handlers struct {
	running func() Server
}

// Bindings are the module's operations with their handlers, which call the server that running gives.
func Bindings(running func() Server) []routing.Binding {
	handle := handlers{running}
	return []routing.Binding{
		routing.Bind(conversationops.DecideSuggestion, handle.decideSuggestion, routing.Hooks{
			Project: handle.commentProject, ID: handle.commentID, AuthorizeStoredSuccess: handle.repeatedDecision,
		}),
	}
}

func (h handlers) decideSuggestion(ctx context.Context, in *conversationops.DecideSuggestionInput) (*conversationops.DecideSuggestionAnswer, error) {
	request, _ := routing.RequestOf(ctx)
	decided, err := h.running().DecideSuggestion(ctx, conversations.SuggestionDecision{
		Comment: in.ID, Decision: in.Body.Decision, Read: in.Body.Precondition,
		Actor: correctingActor(in.Callers(), in.Body.Actor), Trees: wantsTrees(request.Headers),
	})
	if err != nil {
		return nil, err
	}
	return &conversationops.DecideSuggestionAnswer{Body: decided}, nil
}

func (h handlers) repeatedDecision(ctx context.Context, request *routing.Request, kept []byte) ([]byte, error) {
	return h.running().RepeatedDecision(ctx, request.PathValue("id"), wantsTrees(request.Headers), kept)
}

func (h handlers) commentProject(ctx context.Context, path routing.PathValues) (project string, private bool, err error) {
	return h.running().CommentProject(ctx, path)
}

func (h handlers) commentID(ctx context.Context, viewer any, _ routing.PathValues, _, prefix string) (string, error) {
	return h.running().CommentOfPrefix(ctx, viewer.(model.Viewer), prefix)
}

func wantsTrees(headers http.Header) bool { return headers.Get(texttrees.Header) == "1" }

func correctingActor(callers routing.Callers, supplied *model.Actor) func() (model.Actor, error) {
	return func() (model.Actor, error) {
		caller, _, err := callers.Admitted()
		if err != nil {
			return model.Actor{}, err
		}
		acting := func() (any, error) { return callers.From(supplied) }
		if conversationkit.CorrectionActsAsPerson(caller.(model.Actor), supplied) {
			acting = callers.Person
		}
		actor, err := acting()
		if err != nil {
			return model.Actor{}, err
		}
		return actor.(model.Actor), nil
	}
}
