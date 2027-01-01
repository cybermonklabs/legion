package access

import (
	"net/http"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/ciphertoken"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var (
	agentTokenMissingRefusal = apicode.Refusal{Condition: apicode.AgentTokenMissing, Code: apicode.AgentTokenNotFound}
)

var tokenScopesInvalidRefusal = apicode.Refusal{Condition: apicode.TokenScopesInvalid, Code: apicode.TokenScopesInput}

func v2TokenIDs() *core.IdRoute { return &core.IdRoute{Reason: "a personal agent token id"} }

type MeV2 struct {
	Kind           string   `json:"kind" enum:"user,agent"`
	Person         *string  `json:"person"`
	Session        *string  `json:"session"`
	Service        *string  `json:"service"`
	Project        *string  `json:"project"`
	ProjectScope   *string  `json:"project_scope"`
	Scopes         []string `json:"scopes"`
	Cut            *string  `json:"cut"`
	MemberKind     *string  `json:"member_kind" enum:"full,restricted"`
	SignInRequired bool     `json:"sign_in_required"`
	Admin          bool     `json:"admin"`
	Origins        []string `json:"origins,omitempty" description:"The origins this Dispatch answers at and reads dashboard links of, as GET /auth/whoami names them: the canonical origin (DISPATCH_SERVER_URL), then each served address (DISPATCH_SERVED_ORIGINS) and each former address (DISPATCH_FORMER_ORIGINS). Absent where the server is configured with neither list. A link at any of these origins names the item its path names."`
}

func (s *Server) GetMeV2(w http.ResponseWriter, r *http.Request) {
	actor, human, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	r, viewer, resolved, err := s.RequestViewerOf(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	me := MeOf(r, actor, human)
	me.MemberKind = MemberKindOf(viewer, resolved)
	me.Admin = s.AdminReaches(r, viewer, "")
	me.Origins = s.Deps.WhoamiOrigins
	core.WriteJSON(w, http.StatusOK, me)
}

func MeOf(r *http.Request, actor model.Actor, human bool) MeV2 {
	me := MeV2{Kind: "agent", Project: actor.Project, Service: actor.Service, Scopes: WhoamiScopes(actor.Credential)}
	switch {
	case human:
		me.Kind, me.Person, me.Project, me.Service = "user", new(actor.ID), nil, nil
	case actor.Owner != nil && (actor.Credential == nil || !actor.Credential.ResultsOnly):
		me.Person = new(model.CanonicalLogin(*actor.Owner))
	}
	if !human && actor.Kind == "session" && actor.ID != "" {
		me.Session = new(actor.ID)
	}
	if actor.Credential != nil && !actor.Credential.Cut.IsZero() {
		me.Cut = new(core.CutText(actor.Credential.Cut))
	}
	if !human && actor.Credential != nil && actor.Credential.ProjectScope != "" {
		me.ProjectScope = new(actor.Credential.ProjectScope)
	}
	_, broker := ciphertoken.Presented(r)
	me.SignInRequired = core.SignInRefusal(actor, broker) != nil
	return me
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
	core.WriteJSON(w, http.StatusOK, core.PageOf(tokens, core.V2Query[agentTokensV2Query](r).PageQuery))
}

type tokenListQuery struct {
	routing.ListQuery `dispatch:"private"`
}

var tokenOrder = keyset.Order{Name: "created_at", Fixed: true, Columns: []keyset.Column{
	{Type: keyset.Time, Descending: true}, {Type: keyset.UUID, Descending: true},
}}

func tokenPlace(token model.AgentToken) keyset.Place {
	return keyset.Place{keyset.TimeValue(token.CreatedAt), keyset.UUIDValue(uuid.MustParse(token.ID))}
}

func (s *Server) listTokens(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	page, err := core.OpenListPage(r, tokenOrder, core.V2Query[tokenListQuery](r).Limit)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	tokens, err := s.agentTokensOf(r, actor.ID)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	total := len(tokens)
	tokens, next := keyset.Sort(page, tokens, tokenPlace)
	core.WriteJSON(w, http.StatusOK, routing.NewList(tokens, total, next))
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

func (s *Server) authorizeAgentTokenKeyV2(w http.ResponseWriter, r *http.Request) bool {
	return s.authorizeStoredAgentToken(w, r, missingAgentTokenV2(r.PathValue("id")))
}

func (s *Server) authorizeStoredAgentTokenV2(w http.ResponseWriter, r *http.Request, _ []byte) bool {
	return s.authorizeAgentTokenKeyV2(w, r)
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

func (s *Server) authorizeAgentTokenRevokeKey(w http.ResponseWriter, r *http.Request) bool {
	_, ok := s.agentTokenRevokerV2(w, r)
	return ok
}

func (s *Server) agentTokenRevokerV2(w http.ResponseWriter, r *http.Request) (model.Actor, bool) {
	actor, ok := s.ActingPerson(w, r)
	if !ok {
		return model.Actor{}, false
	}
	viewer, err := s.CallerViewer(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return model.Actor{}, false
	}
	if credentialListsProjects(r) || !core.Administers(viewer, s.Deps.Admins) {
		s.WriteHandlerError(w, r, noRevocableAgentTokenV2(r.PathValue("id")))
		return model.Actor{}, false
	}
	return actor, true
}

func (s *Server) revokeAnyAgentTokenV2(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.agentTokenRevokerV2(w, r)
	if !ok {
		return
	}
	missing := noRevocableAgentTokenV2(r.PathValue("id"))
	id, named := access.CanonicalID(r.PathValue("id"))
	if !named {
		s.WriteHandlerError(w, r, missing)
		return
	}
	revoked, err := s.revokeAgentTokenOf(r.Context(), store.OwnerRevokesAnyPersonalToken, id, actor.ID, agentTokenReach{every: true})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if !revoked {
		s.WriteHandlerError(w, r, missing)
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
