package access

import (
	"net/http"

	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/dispatchops/me"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var (
	agentTokenMissingRefusal = apicode.Refusal{Condition: apicode.AgentTokenMissing, Code: apicode.AgentTokenNotFound}
)

var tokenScopesInvalidRefusal = apicode.Refusal{Condition: apicode.TokenScopesInvalid, Code: apicode.TokenScopesInput}

func v2TokenIDs() *routing.IDRoute { return &routing.IDRoute{Reason: "a personal agent token id"} }

func MeOf(r *http.Request, actor model.Actor, human bool) me.MeV2 {
	who := me.MeV2{Kind: "agent", Project: actor.Project, ProjectLost: core.TieOf(actor).Lost(), Service: actor.Service, Scopes: WhoamiScopes(actor.Credential)}
	switch {
	case human:
		who.Kind, who.Person, who.Project, who.Service = "user", new(actor.ID), nil, nil
	case actor.Owner != nil && (actor.Credential == nil || !actor.Credential.ResultsOnly):
		who.Person = new(model.CanonicalLogin(*actor.Owner))
	}
	if !human && actor.Kind == "session" && actor.ID != "" {
		who.Session = new(actor.ID)
	}
	if actor.Credential != nil && !actor.Credential.Cut.IsZero() {
		who.Cut = new(core.CutText(actor.Credential.Cut))
	}
	if !human && actor.Credential != nil && actor.Credential.ProjectScope != "" {
		who.ProjectScope = new(actor.Credential.ProjectScope)
	}
	_, broker := ciphertoken.Presented(r)
	who.SignInRequired = core.SignInRefusal(actor, broker) != nil
	return who
}

type agentTokensV2Query struct {
	core.PageQuery `dispatch:"private"`
}

func (s *Server) listAgentTokensV2(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	tokens, err := s.agentTokensOf(r, actor.ID)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, core.PageOf(tokens, core.V2Query[agentTokensV2Query](r).PageQuery))
}

func (s *Server) createAgentTokenV2(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	s.createAgentTokenFrom(w, r, actor, core.V2Body[createAgentTokenInput](r))
}

func missingAgentTokenV2(id string) error {
	return core.Errorf(apicode.AgentTokenNotFound, "you hold no agent token %s", id)
}

func (s *Server) authorizeStoredAgentTokenV2(w http.ResponseWriter, r *http.Request, stored []byte) ([]byte, bool) {
	return stored, s.authorizeStoredAgentToken(w, r, missingAgentTokenV2(r.PathValue("id")))
}

func (s *Server) revokeAgentTokenV2(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	reach, held := s.requireAgentToken(w, r, actor.ID, missingAgentTokenV2(r.PathValue("id")))
	if !held {
		return
	}
	revoked, err := s.revokeAgentTokenOf(r.Context(), store.OwnerManagesPersonalTokens, r.PathValue("id"), actor.ID, reach)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if !revoked {
		s.WriteHandlerError(w, r, missingAgentTokenV2(r.PathValue("id")))
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func noRevocableAgentTokenV2(id string) error {
	return core.Errorf(apicode.AgentTokenNotFound, "you can revoke no agent token %s here", id)
}

type tokenRevoke struct {
	id, by string
	rule   ownerrule.Rule
	reach  agentTokenReach
}

func (s *Server) tokenRevokeV2(w http.ResponseWriter, r *http.Request) (tokenRevoke, bool) {
	actor, ok := s.ActingPerson(w, r)
	if !ok {
		return tokenRevoke{}, false
	}
	rule, reach, err := s.tokenRevokeRule(r)
	id, named := access.CanonicalID(r.PathValue("id"))
	if err == nil && !named {
		err = noRevocableAgentTokenV2(r.PathValue("id"))
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return tokenRevoke{}, false
	}
	return tokenRevoke{id: id, by: actor.ID, rule: rule, reach: reach}, true
}

func (s *Server) tokenRevokeRule(r *http.Request) (ownerrule.Rule, agentTokenReach, error) {
	viewer, err := s.CallerViewer(r)
	if err != nil {
		return "", agentTokenReach{}, err
	}
	caller, _, ok := core.AdmittedCallerOf(r)
	if !ok {
		return "", agentTokenReach{}, core.ErrNoAdmittedCaller
	}
	approveOnly := caller.Credential != nil && caller.Credential.ApproveOnly
	if core.Administers(viewer, s.Deps.Admins) && !credentialListsProjects(r) && !approveOnly {
		return store.OwnerRevokesAnyPersonalToken, agentTokenReach{every: true}, nil
	}
	reach, err := s.agentTokenReachOf(r)
	return store.OwnerManagesPersonalTokens, reach, err
}

func (s *Server) authorizeStoredTokenRevokeV2(w http.ResponseWriter, r *http.Request, stored []byte) ([]byte, bool) {
	return stored, s.authorizeTokenRevokeKeyV2(w, r)
}

func (s *Server) authorizeTokenRevokeKeyV2(w http.ResponseWriter, r *http.Request) bool {
	revoke, ok := s.tokenRevokeV2(w, r)
	if !ok || revoke.rule == store.OwnerRevokesAnyPersonalToken {
		return ok
	}
	held, err := s.holdsAgentToken(r.Context(), revoke.id, revoke.by, revoke.reach)
	if err == nil && !held {
		err = noRevocableAgentTokenV2(r.PathValue("id"))
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
	}
	return err == nil
}

func (s *Server) revokeTokenV2(w http.ResponseWriter, r *http.Request) {
	revoke, ok := s.tokenRevokeV2(w, r)
	if !ok {
		return
	}
	revoked, err := s.revokeAgentTokenOf(r.Context(), revoke.rule, revoke.id, revoke.by, revoke.reach)
	if err == nil && !revoked {
		err = noRevocableAgentTokenV2(r.PathValue("id"))
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) updateAgentTokenV2(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	reach, held := s.requireAgentToken(w, r, actor.ID, missingAgentTokenV2(r.PathValue("id")))
	if !held {
		return
	}
	s.updateAgentTokenScopesFrom(w, r, actor, reach, core.V2Body[updateAgentTokenScopesInput](r))
}
