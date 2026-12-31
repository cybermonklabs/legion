package api

import (
	"context"
	"errors"
	"fmt"

	"net/http"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiMoveCore "github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (s *server) hideAgentOrigins(route core.ApiRoute, next http.HandlerFunc) http.HandlerFunc {
	stored := route.Shape.Opaque != "" && route.Shape.Response == nil
	return func(w http.ResponseWriter, r *http.Request) {
		caller, _, admitted := core.AdmittedCallerOf(r)
		if !admitted {
			next(w, r)
			return
		}
		r = core.RequestWithViewer(r, caller)
		answer := &core.OriginWriter{ResponseWriter: w, Ctx: r.Context(), Stored: stored, ByBlock: route.Read.HidesOriginsByBlock}
		next(answer, r)
		if answer.Held != nil {
			s.writeWithoutHiddenOrigins(answer, r)
			releaseAnswer(answer.Held)
		}
	}
}

func (s *server) writeWithoutHiddenOrigins(answer *apiMoveCore.OriginWriter, r *http.Request) {
	ctx, header := r.Context(), answer.Header()
	body, err := s.withoutHiddenOrigins(ctx, header, answer.Held.Bytes())
	if err != nil {
		header.Del("Content-Length")
		header.Del("ETag")
		s.WriteHandlerError(answer.ResponseWriter, r, fmt.Errorf("read the agents that the answer names: %w", err))
		return
	}
	answer.ResponseWriter.WriteHeader(answer.Status)
	if len(body) > 0 {
		_, _ = answer.ResponseWriter.Write(body)
	}
}

func (s *server) withoutHiddenOrigins(ctx context.Context, header http.Header, body []byte) ([]byte, error) {
	agents, err := contracts.FindDispatchAgents(body)
	if err != nil {
		return nil, err
	}
	placed := agents.Placed()
	if len(placed) == 0 {
		return body, nil
	}
	_, unread := s.RequestViewer(ctx)
	viewer, _ := core.ViewerFrom(ctx)
	if access.SeesEveryRow(viewer) {
		return body, nil
	}
	hides, unasked := s.hiddenAgents(ctx, viewer, placed)
	if err := errors.Join(unread, unasked); err != nil {
		s.Log().WarnContext(ctx, "dispatch: an answer leaves without the origins of agents, since it could not be read which of them its caller sees",
			append([]any{"operation", core.RouteName(ctx)}, apirefusal.LogFields(err)...)...)
		header.Del("ETag")
	}
	header.Del("Content-Length")
	return agents.HideOrigins(hides), nil
}

// hiddenAgents tells which of agents viewer does not see: each that names a project hidden from
// viewer, and by one question for all the others each that the list of agents hides, since an agent
// can work in more projects than the one it names. Where the question fails, it hides all that it
// asked for and answers the failure too.
func (s *server) hiddenAgents(ctx context.Context, viewer model.Viewer, agents []contracts.DispatchWorkflowActor) (func(contracts.DispatchWorkflowActor) bool, error) {
	seen, err := s.ProjectVisibleSessions(ctx, s.Database(), apiMoveCore.AgentsToAskFor(viewer, agents), viewer)
	return apiMoveCore.AgentsHiddenFrom(viewer, seen), err
}
