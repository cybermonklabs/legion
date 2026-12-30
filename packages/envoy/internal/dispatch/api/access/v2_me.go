package access

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/ciphertoken"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var (
	agentTokenMissingRefusal = apicode.Refusal{Condition: apicode.AgentTokenMissing, Code: apicode.AgentTokenNotFound}
)

var tokenScopesInvalidRefusal = apicode.Refusal{Condition: apicode.TokenScopesInvalid, Code: apicode.TokenScopesInput}

func v2TokenIDs() *routing.IDRoute { return &routing.IDRoute{Reason: "a personal agent token id"} }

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
	me.MemberKind = core.MemberKindOf(viewer, resolved)
	me.Admin = s.AdminReaches(r, viewer, "")
	routing.WriteJSON(w, http.StatusOK, me)
}

func MeOf(r *http.Request, actor model.Actor, human bool) MeV2 {
	me := MeV2{Kind: "agent", Project: actor.Project, Service: actor.Service, Scopes: core.WhoamiScopes(actor.Credential)}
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
	tokens, err := s.agentTokensOf(r.Context(), actor.ID)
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

func (s *Server) requireAgentTokenV2(w http.ResponseWriter, r *http.Request, owner, id string) bool {
	return s.RequireHeldV2(w, r, id, "agent token", `select exists (
		select 1 from agent_tokens where id = $1 and owner = $2
		union all
		select 1 from agent_read_tokens where id = $1 and owner = $2
	)`,
		core.Errorf(apicode.AgentTokenNotFound, "you hold no agent token %s", id), owner)
}

func (s *Server) revokeAgentTokenV2(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ActingPerson(w, r)
	if !ok || !s.requireAgentTokenV2(w, r, actor.ID, r.PathValue("id")) {
		return
	}
	revoked, err := s.revokeAgentTokenOf(r.Context(), r.PathValue("id"), actor.ID)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if !revoked {
		core.WriteError(w, r, apicode.AgentTokenNotFound, "you hold no agent token "+r.PathValue("id"))
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) updateAgentTokenV2(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ActingPerson(w, r)
	if !ok || !s.requireAgentTokenV2(w, r, actor.ID, r.PathValue("id")) {
		return
	}
	s.updateAgentTokenScopesFrom(w, r, actor, core.V2Body[updateAgentTokenScopesInput](r))
}
