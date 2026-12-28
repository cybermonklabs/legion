package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (s *server) brokerCredentialActor(r *http.Request) (model.Actor, bool, error) {
	actor, _, ok := admittedCallerOf(r)
	if !ok {
		return model.Actor{}, false, errNoAdmittedCaller
	}
	if _, presented := ciphertoken.Presented(r); !presented {
		return model.Actor{}, false, nil
	}
	return actor, true, nil
}

func (s *server) callerProject(r *http.Request) (string, bool, error) {
	actor, broker, err := s.brokerCredentialActor(r)
	if err != nil {
		return "", false, err
	}
	if !broker || actor.Project == nil || *actor.Project == "" {
		return "", false, nil
	}
	return *actor.Project, true, nil
}

func (s *server) callerSession(r *http.Request) (string, bool, error) {
	actor, broker, err := s.brokerCredentialActor(r)
	if err != nil {
		return "", false, err
	}
	if !broker || actor.Kind != "session" || actor.ID == "" {
		return "", false, nil
	}
	return actor.ID, true, nil
}

type projectResolver func(ctx context.Context, q store.Queryer, r *http.Request) (project string, private, found bool, err error)

func (s *server) resolverOf(of projectPath) (projectResolver, bool) {
	switch of {
	case projectPathIssue:
		return s.projectOfIssue, true
	case projectPathProject:
		return s.projectOfProject, true
	case projectPathArtifact:
		return s.projectOfArtifact, true
	case projectPathAsk:
		return s.projectOfAsk, true
	case projectPathComment:
		return s.projectOfComment, true
	case projectPathMessage:
		return s.projectOfMessage, true
	case projectPathResult:
		return s.projectOfCheckResult, true
	case projectPathHandoff:
		return s.projectOfHandoff, true
	case projectPathMarkedDocument:
		return s.projectOfMarkedDocument, true
	}
	return nil, false
}

func projectPathOf(pattern string) projectPath {
	for _, prefix := range []string{versionPrefix(apiV1), versionPrefix(apiV2)} {
		if after, versioned := strings.CutPrefix(pattern, prefix); versioned {
			pattern = after
			break
		}
	}
	switch {
	case addresses(pattern, "/issues/{key}"), addresses(pattern, "/me/issues/{key}"):
		return projectPathIssue
	case addresses(pattern, "/projects/{key}"):
		return projectPathProject
	case addresses(pattern, "/artifacts/{id}"), addresses(pattern, "/me/documents/{id}/read"):
		return projectPathArtifact
	case addresses(pattern, "/asks/{id}"):
		return projectPathAsk
	case addresses(pattern, "/comments/{id}"):
		return projectPathComment
	case addresses(pattern, "/messages/{id}"):
		return projectPathMessage
	case addresses(pattern, "/results/{id}"):
		return projectPathResult
	case addresses(pattern, "/handoffs/{id}"):
		return projectPathHandoff
	case addresses(pattern, "/broadcasts/{id}"):
		return projectPathBroadcast
	}
	return projectPathNone
}

func (s *server) secondProjectResolverFor(route apiRoute) projectResolver {
	if route.ProjectOf == projectPathResult {
		return projectOfRetractedCheck
	}
	return nil
}

func addresses(pattern, prefix string) bool {
	return pattern == prefix || strings.HasPrefix(pattern, prefix+"/")
}

func (s *server) projectOfIssue(ctx context.Context, q store.Queryer, r *http.Request) (project string, private, found bool, err error) {
	return issueProject(ctx, q, r.PathValue("key"))
}

func issueProject(ctx context.Context, q store.Queryer, key string) (project string, private, found bool, err error) {
	return scanProjectKey(q.QueryRow(ctx, `
		select i.project_key, p.visibility = 'private'
		from public.issues i
		join public.projects p on p.key = i.project_key
		where i.key = $1
	`, key))
}

func resolveProjectScope(ctx context.Context, q store.Queryer, r *http.Request, resolve projectResolver) (project string, private, found bool, err error) {
	err = store.AsOwnerIn(ctx, q, store.OwnerFiltersIssueKeys, func(q store.Queryer) error {
		project, private, found, err = resolve(ctx, q, r)
		return err
	})
	return project, private, found, err
}

func (s *server) projectOfProject(ctx context.Context, q store.Queryer, r *http.Request) (project string, private, found bool, err error) {
	return scanProjectKey(q.QueryRow(ctx, `select key, visibility = 'private' from public.projects where key = $1`, r.PathValue("key")))
}

func (s *server) projectOfArtifact(ctx context.Context, q store.Queryer, r *http.Request) (project string, private, found bool, err error) {
	return artifactProject(ctx, q, r.PathValue("id"))
}

func artifactProject(ctx context.Context, q store.Queryer, id string) (project string, private, found bool, err error) {
	if _, ok := postgresUUID(id); !ok {
		return "", false, false, nil
	}
	return scanProjectKey(q.QueryRow(ctx, `
		select coalesce(a.project_key, ''), coalesce(p.visibility = 'private', false)
		from public.artifacts a
		left join public.projects p on p.key = a.project_key
		where a.id = $1
	`, id))
}

func postgresUUID(value string) (string, bool) {
	if strings.HasPrefix(value, "{") {
		if !strings.HasSuffix(value, "}") {
			return "", false
		}
		value = value[1 : len(value)-1]
	}
	digits := make([]byte, 0, 32)
	for index := range len(value) {
		c := value[index]
		switch {
		case c == '-' && len(digits) > 0 && len(digits)%4 == 0 && len(digits) < 32 && value[index-1] != '-':
		case len(digits) < 32 && ('0' <= c && c <= '9' || 'a' <= c && c <= 'f' || 'A' <= c && c <= 'F'):
			digits = append(digits, c|0x20)
		default:
			return "", false
		}
	}
	if len(digits) != 32 || strings.HasSuffix(value, "-") {
		return "", false
	}
	return string(digits[:8]) + "-" + string(digits[8:12]) + "-" + string(digits[12:16]) + "-" + string(digits[16:20]) + "-" + string(digits[20:]), true
}

func (s *server) projectOfMarkedDocument(ctx context.Context, q store.Queryer, r *http.Request) (project string, private, found bool, err error) {
	if r.PathValue("kind") != "document" {
		return "", false, false, nil
	}
	return artifactProject(ctx, q, r.PathValue("id"))
}

func (s *server) projectOfAsk(ctx context.Context, q store.Queryer, r *http.Request) (project string, private, found bool, err error) {
	return askProject(ctx, q, r.PathValue("id"))
}

func askProject(ctx context.Context, q store.Queryer, id string) (project string, private, found bool, err error) {
	return scanProjectKey(q.QueryRow(ctx, `
		select coalesce(i.project_key, ar.project_key, ''), coalesce(p.visibility = 'private', false)
		from asks a`+inboxsql.AskedOfPersonJoins+`
		where a.id = $1 and (a.issue_key is null or i.key is not null)
	`, id))
}

func (s *server) projectOfComment(ctx context.Context, q store.Queryer, r *http.Request) (project string, private, found bool, err error) {
	return commentProject(ctx, q, r.PathValue("id"))
}

func commentProject(ctx context.Context, q store.Queryer, id string) (project string, private, found bool, err error) {
	return scanProjectKey(q.QueryRow(ctx, `
		select coalesce(i.project_key, ar.project_key, ''), coalesce(p.visibility = 'private', false)
		from comments c
		left join issues i on i.key = c.issue_key
		left join artifacts ar on ar.id = c.artifact_id`+inboxsql.OwnerProjectJoin+`
		where c.id = $1 and (c.issue_key is null or i.key is not null)
	`, id))
}

func (s *server) projectOfMessage(ctx context.Context, q store.Queryer, r *http.Request) (project string, private, found bool, err error) {
	return messageProject(ctx, q, r.PathValue("id"))
}

func messageProject(ctx context.Context, q store.Queryer, id string) (project string, private, found bool, err error) {
	return scanProjectKey(q.QueryRow(ctx, `
		select coalesce(i.project_key, ''), coalesce(p.visibility = 'private', false)
		from messages m
		left join issues i on i.key = m.issue_key
		left join projects p on p.key = i.project_key
		where m.id = $1 and (m.issue_key is null or i.key is not null)
	`, id))
}

func (s *server) projectOfHandoff(ctx context.Context, q store.Queryer, r *http.Request) (project string, private, found bool, err error) {
	return scanProjectKey(q.QueryRow(ctx, `
		select i.project_key, p.visibility = 'private'
		from handoffs h
		join issues i on i.key = h.issue_key
		join projects p on p.key = i.project_key
		where h.id = $1
	`, r.PathValue("id")))
}

func (s *server) projectOfCheckResult(ctx context.Context, q store.Queryer, r *http.Request) (project string, private, found bool, err error) {
	return scanProjectKey(q.QueryRow(ctx, `
		select coalesce(i.project_key, ''), coalesce(p.visibility = 'private', false)
		from check_results c
		left join issues i on i.key = c.issue_key
		left join projects p on p.key = i.project_key
		where c.id = $1 and (c.issue_key is null or i.key is not null)
	`, r.PathValue("id")))
}

func checkIssueProject(ctx context.Context, q store.Queryer, caller, checkIssue string) (string, bool, error) {
	var project string
	var private, found bool
	err := store.AsOwnerIn(ctx, q, store.OwnerFiltersIssueKeys, func(q store.Queryer) error {
		var err error
		project, private, found, err = issueProject(ctx, q, checkIssue)
		return err
	})
	if err != nil {
		return "", false, err
	}
	if !found {
		return "", false, errorf(apicode.ProjectScope,
			"this request's credential names project %s, and the check's issue %s belongs to no project", caller, checkIssue)
	}
	return project, private, nil
}

func projectVisibility(ctx context.Context, q queryer, key string) (private, found bool, err error) {
	err = q.QueryRow(ctx, `select visibility = 'private' from projects where key = $1`, key).Scan(&private)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, false, nil
	}
	if err != nil {
		return false, false, err
	}
	return private, true, nil
}

func scanProjectKey(row pgx.Row) (project string, private, found bool, err error) {
	if err := row.Scan(&project, &private); err != nil {
		if unaddressed(err) {
			return "", false, false, nil
		}
		return "", false, false, err
	}
	return project, private, true, nil
}

func unaddressed(err error) bool {
	return errors.Is(err, pgx.ErrNoRows) || store.ReadSQLState(err).Is(pgerrcode.InvalidTextRepresentation)
}

func findsItemAsPerson(route apiRoute) bool {
	switch route.ProjectOf {
	case projectPathComment, projectPathMessage, projectPathResult:
		return route.Version == apiV2 || holdsSegments(route.Pattern, "/deliveries") || holdsSegments(route.Pattern, "/followers")
	}
	return false
}

func (s *server) withinProjectScope(route apiRoute, handler http.HandlerFunc) http.HandlerFunc {
	switch route.Scope {
	case scopeProject:
		resolve, addressed := s.resolverOf(route.ProjectOf)
		second := s.secondProjectResolverFor(route)
		namesDocumentByID, asPerson := readsDocumentByID(route, documentRowOf(route)), findsItemAsPerson(route)
		if !addressed {
			return func(w http.ResponseWriter, r *http.Request) {
				covers, scoped, err := s.callerProject(r)
				if err != nil {
					s.writeHandlerError(w, r, err)
					return
				}
				if !scoped {
					handler(w, r)
					return
				}
				s.writeHandlerError(w, r, projectScopeRefusal(r, route, covers))
			}
		}
		return func(w http.ResponseWriter, r *http.Request) {
			caller, broker, err := s.brokerCredentialActor(r)
			if err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
			if !broker || caller.Project == nil || *caller.Project == "" {
				handler(w, r)
				return
			}
			covers := *caller.Project
			r = requestWithViewer(r, caller)
			viewer, err := s.requestViewer(r.Context())
			if err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
			resultsOnly := caller.Credential != nil && caller.Credential.ResultsOnly
			delegated := caller.Credential != nil && caller.Credential.Delegated && !route.DelegationRead
			credential := access.Credential{Listed: []string{covers}, Restricted: resultsOnly || viewer.Restricted || delegated || route.OwnProjectOnly}
			belongsTo, private, _, err := resolveProjectScope(r.Context(), s.deps.Store.Pool, r, resolve)
			if err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
			if belongsTo == "" || hidesPathTarget(r) || !access.CredentialCovers(credential, belongsTo, private) {
				s.writeHandlerError(w, r, projectScopeRefusal(r, route, covers))
				return
			}
			hidden := !access.SeesEveryRow(viewer) && !viewerReads(viewer, belongsTo)
			if hidden && (asPerson || namesDocumentByID && private) {
				s.writeHandlerError(w, r, projectScopeRefusal(r, route, covers))
				return
			}
			if second != nil {
				checkProject, checkPrivate, _, err := resolveProjectScope(r.Context(), s.deps.Store.Pool, r, second)
				if err != nil {
					s.writeHandlerError(w, r, err)
					return
				}
				if checkProject == "" || !access.CredentialCovers(credential, checkProject, checkPrivate) {
					s.writeHandlerError(w, r, projectScopeRefusal(r, route, covers))
					return
				}
			}
			handler(w, r)
		}
	case scopeDeployment:
		return func(w http.ResponseWriter, r *http.Request) {
			covers, scoped, err := s.callerProject(r)
			if err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
			if !scoped {
				handler(w, r)
				return
			}
			writeError(w, r, apicode.ProjectScopeDeployment, fmt.Sprintf(
				"this request's credential names project %s, and %s %s belongs to the deployment rather than to a project",
				covers, route.Method, route.Pattern))
		}
	default:
		return handler
	}
}

func outsideProjectScopeError(covers string) *apiError {
	return errorf(apicode.ProjectScope,
		"this request's credential names project %s, and this write resolves to no project", covers)
}

func (s *server) refusesSessionOtherThanProved(w http.ResponseWriter, r *http.Request, method, pattern, addressed string) bool {
	proved, provedOne, err := s.callerSession(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return true
	}
	if !provedOne || addressed == proved {
		return false
	}
	writeError(w, r, apicode.SessionScope, fmt.Sprintf(
		"this request's credential acts for a session of its own. %s %s writes into session %s. GET /api/v1/whoami names the credential's session",
		method, pattern, addressed))
	return true
}

func addressesOneSession(route apiRoute) bool {
	return route.Scope == scopeSession && route.SessionPath != ""
}

func (s *server) writeNeedsASignedInPerson(route apiRoute, handler http.HandlerFunc) http.HandlerFunc {
	deploysScope := route.DeploysScope
	return func(w http.ResponseWriter, r *http.Request) {
		caller, _, ok := s.admittedCaller(w, r)
		if !ok {
			return
		}
		if !deploysScope && caller.Credential != nil && caller.Credential.DeploysOnly {
			writeError(w, r, apicode.DeploysOnlyToken, s.deploysRefusal)
			return
		}
		service, required, err := s.signInRequired(r)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		if !required {
			handler(w, r)
			return
		}
		writeError(w, r, apicode.SignInRequired, fmt.Sprintf(
			"this request's credential acts for service %s and no person, so there is nobody to "+
				"record this write under; run `agent-secrets login` on this machine and try again",
			service))
	}
}

func (s *server) signInRequired(r *http.Request) (string, bool, error) {
	actor, broker, err := s.brokerCredentialActor(r)
	if err != nil {
		return "", false, err
	}
	if !broker || actor.Owner != nil || actor.Service == nil || writesAsItsService(actor.Credential) || (actor.Credential != nil && actor.Credential.ReadOnly) {
		return "", false, nil
	}
	return *actor.Service, true, nil
}

var writingServiceScopes = []string{ciphertoken.ProjectScopeNamed, ciphertoken.ProjectScopePublic, ciphertoken.ProjectScopeDeploys}

func writesAsItsService(credential *model.Credential) bool {
	return credential != nil && slices.Contains(writingServiceScopes, credential.ProjectScope)
}

func (s *server) undecidableWrites(routes []apiRoute) []string {
	var undecidable []string
	for _, route := range routes {
		if route.Method == http.MethodGet {
			continue
		}
		name := route.Method + " " + route.Pattern
		switch route.Scope {
		case scopeSession, scopeDeployment, scopeProjectInBody, scopeNoWrite:
		case scopeProject:
			if _, addressed := s.resolverOf(route.ProjectOf); !addressed {
				undecidable = append(undecidable, name+": classed as a project's write, but its address names no object whose project can be resolved")
			}
		default:
			source := "routeDecl.WriteClass"
			if route.columns {
				source = "its Scope column"
			}
			undecidable = append(undecidable, name+": no write class ("+source+")")
		}
	}
	return undecidable
}
