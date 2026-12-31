package api

import (
	"context"

	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type dispatchUser struct {
	Login string `json:"login"`
}

type listUsersResponse struct {
	Users []dispatchUser `json:"users"`
}

func (s *server) listUsers(w http.ResponseWriter, r *http.Request) {
	users, err := s.signedInUsers(r.Context())
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, listUsersResponse{Users: users})
}

func (s *server) signedInUsers(ctx context.Context) ([]dispatchUser, error) {
	rows, err := s.Deps.Store.Pool.Query(ctx, `select email from people order by email`)
	if err != nil {
		return nil, fmt.Errorf("list people: %w", err)
	}
	users, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (dispatchUser, error) {
		var user dispatchUser
		err := row.Scan(&user.Login)
		return user, err
	})
	if err != nil {
		return nil, fmt.Errorf("list people: %w", err)
	}
	return users, nil
}

type directoryPerson struct {
	Name  *string `json:"name"`
	Email string  `json:"email"`
}

func (s *server) listPeople(w http.ResponseWriter, r *http.Request) {
	rows, err := s.Deps.Store.Pool.Query(r.Context(), `select name, email from people order by email`)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	people, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (directoryPerson, error) {
		var person directoryPerson
		err := row.Scan(&person.Name, &person.Email)
		return person, err
	})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if people == nil {
		people = []directoryPerson{}
	}
	core.WriteJSON(w, http.StatusOK, people)
}

type whoamiUser struct {
	Kind       string   `json:"kind" enum:"user"`
	Login      string   `json:"login"`
	Scopes     []string `json:"scopes"`
	MemberKind *string  `json:"member_kind,omitempty" enum:"full,restricted" description:"full: the person sees every public project and the private projects whose lists name them. restricted: they see only the projects whose lists name them. Absent from a Dispatch older than the field."`
	Origins    []string `json:"origins,omitempty" description:"The origins this Dispatch answers at and reads dashboard links of, as GET /auth/whoami names them: the canonical origin (DISPATCH_SERVER_URL), then each served address (DISPATCH_SERVED_ORIGINS) and each former address (DISPATCH_FORMER_ORIGINS). Absent where the server is configured with neither list. A link at any of these origins names the item its path names."`
}

type whoamiAgent struct {
	Cut            *string  `json:"cut"`
	Kind           string   `json:"kind" enum:"agent"`
	Owner          *string  `json:"owner"`
	Project        *string  `json:"project"`
	Scopes         []string `json:"scopes"`
	Service        *string  `json:"service"`
	Session        *string  `json:"session"`
	MemberKind     *string  `json:"member_kind,omitempty" enum:"full,restricted" description:"The member kind of the person the credential acts for: full sees every public project and the private projects whose lists name them, restricted only the projects whose lists name them. Absent for a credential that acts for no person, and from a Dispatch older than the field."`
	ProjectScope   string   `json:"project_scope,omitempty"`
	ProjectLost    bool     `json:"project_lost,omitempty" description:"True for a token that named one project and lost it: Dispatch refuses it every write that belongs to the whole deployment and everything in a private project, which it does not do to a token that never named one. The lost project is not named. Absent for every other credential, and from a Dispatch older than the field."`
	SignInRequired bool     `json:"sign_in_required"`
	Origins        []string `json:"origins,omitempty" description:"The origins this Dispatch answers at and reads dashboard links of, as GET /auth/whoami names them: the canonical origin (DISPATCH_SERVER_URL), then each served address (DISPATCH_SERVED_ORIGINS) and each former address (DISPATCH_FORMER_ORIGINS). Absent where the server is configured with neither list. A link at any of these origins names the item its path names."`
}

func (s *server) whoami(w http.ResponseWriter, r *http.Request) {
	actor, human, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	r, viewer, resolved, err := s.RequestViewerOf(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	memberKind := core.MemberKindOf(viewer, resolved)
	scopes := core.WhoamiScopes(actor.Credential)
	origins := s.Deps.WhoamiOrigins
	if human {
		core.WriteJSON(w, http.StatusOK, whoamiUser{Kind: "user", Login: actor.ID, Scopes: scopes, MemberKind: memberKind, Origins: origins})
		return
	}
	var owner *string
	if actor.Owner != nil {
		owner = new(model.CanonicalLogin(*actor.Owner))
	}
	var session *string
	if actor.Kind == "session" && actor.ID != "" {
		session = &actor.ID
	}
	var projectScope string
	if actor.Credential != nil {
		projectScope = actor.Credential.ProjectScope
	}
	var cut *string
	if credential := actor.Credential; credential != nil && !credential.Cut.IsZero() {
		cut = new(core.CutText(credential.Cut))
	}
	_, signInRequired, err := s.SignInRequired(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, whoamiAgent{
		Cut:            cut,
		Kind:           "agent",
		Owner:          owner,
		Project:        actor.Project,
		Scopes:         scopes,
		Service:        actor.Service,
		Session:        session,
		MemberKind:     memberKind,
		ProjectScope:   projectScope,
		ProjectLost:    core.TieOf(actor).Lost(),
		SignInRequired: signInRequired,
		Origins:        origins,
	})
}
