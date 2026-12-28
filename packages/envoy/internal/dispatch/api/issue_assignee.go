package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (s *server) parseIssueAssignee(ctx context.Context, raw json.RawMessage, issueKey string) (assignee *string, provided bool, err error) {
	return decodeTriState(raw, nil, func(raw json.RawMessage) (*string, error) {
		var login string
		if err := json.Unmarshal(raw, &login); err != nil {
			return nil, errorf(apicode.InvalidIssue, "assignee must be a person's email or null")
		}
		canonical, err := s.allowedProjectLogin(ctx, login, func() (string, error) {
			project, _, _, err := issueProject(ctx, s.deps.Store.Pool, issueKey)
			return project, err
		})
		if err != nil {
			return nil, err
		}
		return &canonical, nil
	})
}

func (s *server) allowedLogin(ctx context.Context, login string) (string, error) {
	canonical := model.CanonicalLogin(login)
	known, err := s.signedIn(ctx, canonical)
	if err != nil {
		return "", err
	}
	if !known {
		return "", errorf(apicode.AssigneeNotAllowed, "%q has not signed in to Dispatch", strings.TrimSpace(login))
	}
	return canonical, nil
}

// waitingOnLogin refuses a limited member no login: the refusal would tell a login nobody has
// from a person hidden from them.
func (s *server) waitingOnLogin(ctx context.Context, login string) (string, error) {
	if _, limited := restrictedPersonViewer(ctx); limited {
		return model.CanonicalLogin(login), nil
	}
	return s.allowedLogin(ctx, login)
}

func (s *server) allowedProjectLogin(ctx context.Context, login string, targetProject func() (string, error)) (string, error) {
	viewer, restricted := restrictedPersonViewer(ctx)
	if !restricted {
		return s.allowedLogin(ctx, login)
	}
	canonical := model.CanonicalLogin(login)
	if canonical != "" {
		project, err := targetProject()
		if err != nil {
			return "", err
		}
		people, err := projectNamedPeople(ctx, s.deps.Store.Pool, viewer, project, []string{canonical})
		if err != nil {
			return "", err
		}
		if len(people) != 0 {
			return canonical, nil
		}
	}
	return "", errorf(apicode.AssigneeNotAllowed, "%q is not an available assignee on this project", strings.TrimSpace(login))
}

func (s *server) requireAskRecipientReadsProject(ctx context.Context, tx pgx.Tx, submitted, canonical, project string) error {
	if project == "" {
		return nil
	}
	recipient, err := access.Resolve(ctx, tx, model.BrowserActor(canonical))
	if err != nil {
		return err
	}
	if viewerReads(recipient, project) {
		return nil
	}
	shown := strings.TrimSpace(submitted)
	if _, restricted := restrictedPersonViewer(ctx); restricted {
		return errorf(apicode.AssigneeNotAllowed, "%q is not an available assignee on this project", shown)
	}
	return errorf(apicode.AssigneeNotAllowed, "%q cannot read this project", shown)
}

func (s *server) signedIn(ctx context.Context, canonical string) (bool, error) {
	if canonical == "" {
		return false, nil
	}
	var known bool
	if err := s.deps.Store.Pool.QueryRow(ctx, `select exists(select 1 from people where email = $1)`, canonical).Scan(&known); err != nil {
		return false, fmt.Errorf("read whether a person has signed in: %w", err)
	}
	return known, nil
}

func actorPerson(actor model.Actor) (string, bool) {
	if actor.Kind == "user" {
		return model.CanonicalLogin(actor.ID), true
	}
	if actor.Owner != nil {
		return model.CanonicalLogin(*actor.Owner), true
	}
	return "", false
}

func defaultAssignee(actor model.Actor, parent *string, projectDefault string) *string {
	if login, acts := actorPerson(actor); acts {
		return &login
	}
	if parent != nil {
		return parent
	}
	return &projectDefault
}

type dispatchUser struct {
	Login string `json:"login"`
}

type listUsersResponse struct {
	Users []dispatchUser `json:"users"`
}

func (s *server) listUsers(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	users, err := s.signedInUsers(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, listUsersResponse{Users: users})
}

func (s *server) signedInUsers(ctx context.Context) ([]dispatchUser, error) {
	rows, err := s.deps.Store.Pool.Query(ctx, `select email from people order by email`)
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
	if !s.requireAuthenticated(w, r) {
		return
	}
	rows, err := s.deps.Store.Pool.Query(r.Context(), `select name, email from people order by email`)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	people, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (directoryPerson, error) {
		var person directoryPerson
		err := row.Scan(&person.Name, &person.Email)
		return person, err
	})
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if people == nil {
		people = []directoryPerson{}
	}
	WriteJSON(w, http.StatusOK, people)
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
	SignInRequired bool     `json:"sign_in_required"`
	Origins        []string `json:"origins,omitempty" description:"The origins this Dispatch answers at and reads dashboard links of, as GET /auth/whoami names them: the canonical origin (DISPATCH_SERVER_URL), then each served address (DISPATCH_SERVED_ORIGINS) and each former address (DISPATCH_FORMER_ORIGINS). Absent where the server is configured with neither list. A link at any of these origins names the item its path names."`
}

func (s *server) whoami(w http.ResponseWriter, r *http.Request) {
	actor, human, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	r, viewer, resolved, err := s.requestViewerOf(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	memberKind := memberKindOf(viewer, resolved)
	scopes := whoamiScopes(actor.Credential)
	origins := s.deps.WhoamiOrigins
	if human {
		WriteJSON(w, http.StatusOK, whoamiUser{Kind: "user", Login: actor.ID, Scopes: scopes, MemberKind: memberKind, Origins: origins})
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
		cut = new(cutText(credential.Cut))
	}
	_, signInRequired := s.signInRequired(r)
	WriteJSON(w, http.StatusOK, whoamiAgent{
		Cut:            cut,
		Kind:           "agent",
		Owner:          owner,
		Project:        actor.Project,
		Scopes:         scopes,
		Service:        actor.Service,
		Session:        session,
		MemberKind:     memberKind,
		ProjectScope:   projectScope,
		SignInRequired: signInRequired,
		Origins:        origins,
	})
}

func whoamiScopes(credential *model.Credential) []string {
	switch {
	case credential == nil:
		return []string{}
	case credential.DeploysOnly:
		return []string{ciphertoken.ScopeDeploys}
	case credential.ReadOnly:
		return append(slices.Clip(credential.Scopes), model.ScopeRead)
	case len(credential.Scopes) == 0:
		return []string{}
	}
	return credential.Scopes
}

func memberKindOf(viewer model.Viewer, resolved bool) *string {
	switch {
	case !resolved || viewer.Person == "":
		return nil
	case viewer.Restricted:
		return new(string(model.MemberRestricted))
	}
	return new(string(model.MemberFull))
}
