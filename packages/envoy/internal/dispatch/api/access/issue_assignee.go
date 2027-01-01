package access

import (
	"context"

	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cipheroauth"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"slices"
)

type dispatchUser struct {
	Login string  `json:"login"`
	Name  *string `json:"name,omitempty" description:"The name the person's sign-in gave, as GET /api/v1/people answers it. Absent until a sign-in supplies a name claim, and from a Dispatch older than the field."`
}

type listUsersResponse struct {
	Users []dispatchUser `json:"users"`
}

func (s *Server) listUsers(w http.ResponseWriter, r *http.Request) {
	users, err := s.signedInUsers(r.Context())
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, listUsersResponse{Users: users})
}

func (s *Server) signedInUsers(ctx context.Context) ([]dispatchUser, error) {
	rows, err := s.Deps.Store.Pool.Query(ctx, `select email, name from people order by email`)
	if err != nil {
		return nil, fmt.Errorf("list people: %w", err)
	}
	users, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (dispatchUser, error) {
		var user dispatchUser
		err := row.Scan(&user.Login, &user.Name)
		return user, err
	})
	if err != nil {
		return nil, fmt.Errorf("list people: %w", err)
	}
	return users, nil
}

func (s *Server) listPeople(w http.ResponseWriter, r *http.Request) {
	rows, err := s.Deps.Store.Pool.Query(r.Context(), `select name, email from people order by email`)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	people, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (core.DirectoryPerson, error) {
		var person core.DirectoryPerson
		err := row.Scan(&person.Name, &person.Email)
		return person, err
	})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if people == nil {
		people = []core.DirectoryPerson{}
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
	ProjectLost    bool     `json:"project_lost,omitempty" description:"True for a token that was held to one project and lost it. Dispatch refuses it everything in a private project and, unlike a token that was never held to one, every write that belongs to the whole deployment. The lost project is not named. Absent for every other credential, and from a Dispatch older than the field."`
	SignInRequired bool     `json:"sign_in_required"`
	Origins        []string `json:"origins,omitempty" description:"The origins this Dispatch answers at and reads dashboard links of, as GET /auth/whoami names them: the canonical origin (DISPATCH_SERVER_URL), then each served address (DISPATCH_SERVED_ORIGINS) and each former address (DISPATCH_FORMER_ORIGINS). Absent where the server is configured with neither list. A link at any of these origins names the item its path names."`
}

func (s *Server) Whoami(w http.ResponseWriter, r *http.Request) {
	actor, human, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	r, viewer, resolved, err := s.RequestViewerOf(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	memberKind := MemberKindOf(viewer, resolved)
	scopes := WhoamiScopes(actor.Credential)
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

func WhoamiScopes(credential *model.Credential) []string {
	switch {
	case credential == nil:
		return []string{}
	case credential.DeploysOnly:
		return []string{cipheroauth.ScopeDeploys}
	case credential.ReadOnly:
		return append(slices.Clip(credential.Scopes), model.ScopeRead)
	case len(credential.Scopes) == 0:
		return []string{}
	}
	return credential.Scopes
}

func MemberKindOf(viewer model.Viewer, resolved bool) *string {
	switch {
	case !resolved || viewer.Person == "":
		return nil
	case viewer.Restricted:
		return new(string(model.MemberRestricted))
	}
	return new(string(model.MemberFull))
}
