package core

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ClaimHolderFor is ClaimHolder in an answer to viewer, without the title of a session of which they are told nothing
// (ListenerVisibleSessions).
func (s *Server) ClaimHolderFor(ctx context.Context, q Queryer, viewer model.Viewer, holder model.Actor, liveTitle string) string {
	if holder.Kind == "session" && !s.toldOfHolder(ctx, q, viewer, holder.ID) {
		holder, liveTitle = hiddenHolder(viewer, holder), ""
	}
	return ClaimHolder(holder, liveTitle)
}

// ClaimHolderInAnswer is ClaimHolderFor the caller of r, whose handler holds no transaction open.
func (s *Server) ClaimHolderInAnswer(r *http.Request, holder model.Actor, liveTitle string) string {
	holder, hidden := s.holderInAnswer(r, holder)
	if hidden {
		liveTitle = ""
	}
	return ClaimHolder(holder, liveTitle)
}

func (s *Server) holderInAnswer(r *http.Request, holder model.Actor) (told model.Actor, hidden bool) {
	if holder.Kind != "session" {
		return holder, false
	}
	r, viewer, resolved, err := s.RequestViewerOf(r)
	if err != nil {
		s.logUnjudgedHolder(r.Context(), err)
		return hiddenHolder(viewer, holder), true
	}
	if !resolved || s.toldOfHolder(r.Context(), s.Database(), viewer, holder.ID) {
		return holder, false
	}
	return hiddenHolder(viewer, holder), true
}

func (s *Server) toldOfHolder(ctx context.Context, q Queryer, viewer model.Viewer, session string) bool {
	if namesHiddenDaemon(viewer, session) {
		return false
	}
	told, err := s.ListenerVisibleSessions(ctx, q, []string{session}, viewer)
	if err != nil {
		s.logUnjudgedHolder(ctx, err)
	}
	return told[session]
}

func (s *Server) logUnjudgedHolder(ctx context.Context, err error) {
	if store.EndedByClient(ctx, err) {
		return
	}
	s.Log().WarnContext(ctx, "dispatch: the refusal of a claim leaves without its holder's title and state, since it could not be read whether its caller sees that agent",
		append([]any{"operation", RouteName(ctx)}, apirefusal.LogFields(err)...)...)
}

func (s *Server) withoutHiddenHolder(r *http.Request, body []byte) ([]byte, error) {
	var refused struct {
		Code  string            `json:"code"`
		Claim *model.IssueClaim `json:"claim"`
	}
	if json.Unmarshal(body, &refused) != nil || refused.Claim == nil ||
		!slices.ContainsFunc(HolderRefusals, func(code apicode.Code) bool { return code.Name() == refused.Code }) {
		return body, nil
	}
	if _, hidden := s.holderInAnswer(r, refused.Claim.Actor); !hidden {
		return body, nil
	}
	body, err := replaceMember(body, "error", func([]byte) ([]byte, error) { return json.Marshal(keptRefusalText) })
	if err != nil {
		return nil, err
	}
	return apirefusal.RestatedProblem(body)
}
