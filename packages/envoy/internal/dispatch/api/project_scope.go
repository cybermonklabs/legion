package api

// Each check runs in one place — withinProjectScope and withinSessionScope, which register
//     but a caller-introspection route, every other write among them (refuseLimitedToken,
// check gives every other caller (withinSeenDocument); and so do an ask and an issue the
// hidden-target layer outside marked (withinSeenTarget), which answer as an id no ask has and a

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (s *server) brokerCredentialActor(r *http.Request) (model.Actor, bool) {
	if _, presented := ciphertoken.Presented(r); !presented {
		return model.Actor{}, false
	}
	actor, _, err := s.optionalActor(r)
	if err != nil {
		return model.Actor{}, false
	}
	return actor, true
}

func (s *server) callerProject(r *http.Request) (string, bool) {
	actor, resolved := s.brokerCredentialActor(r)
	if !resolved || actor.Project == nil || *actor.Project == "" {
		return "", false
	}
	return *actor.Project, true
}

func (s *server) callerSession(r *http.Request) (string, bool) {
	actor, resolved := s.brokerCredentialActor(r)
	if !resolved || actor.Kind != "session" || actor.ID == "" {
		return "", false
	}
	return actor.ID, true
}

type projectResolver func(ctx context.Context, q queryer, path pathValues) (project string, private bool, err error)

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
	if !strings.HasPrefix(pattern, "/") {
		return projectPathNone
	}
	if pattern == "/agents/{session_id}/artifacts" {
		return projectPathSession
	}
	collection, rest, _ := strings.Cut(strings.TrimPrefix(pattern, "/"), "/")
	wildcard, _, _ := strings.Cut(rest, "/")
	of := pathObjectOf(collection, wildcard)
	if of == projectPathSession {
		return projectPathNone
	}
	return of
}

func pathObjectOf(collection, wildcard string) projectPath {
	switch {
	case collection == "issues" && wildcard == "{key}":
		return projectPathIssue
	case collection == "projects" && wildcard == "{key}":
		return projectPathProject
	case collection == "agents" && wildcard == "{session_id}":
		return projectPathSession
	case wildcard != "{id}":
		return projectPathNone
	case collection == "artifacts":
		return projectPathArtifact
	case collection == "asks":
		return projectPathAsk
	case collection == "comments":
		return projectPathComment
	case collection == "messages":
		return projectPathMessage
	case collection == "results":
		return projectPathResult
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

func (s *server) projectOfIssue(ctx context.Context, q queryer, path pathValues) (string, bool, error) {
	return issueProject(ctx, q, path.PathValue("key"))
}

func issueProject(ctx context.Context, q queryer, key string) (project string, private bool, err error) {
	return scanProjectKey(q.QueryRow(ctx, `
		select i.project_key, p.visibility = 'private'
		from public.issues i
		join public.projects p on p.key = i.project_key
		where i.key = $1
	`, key))
}

func (s *server) projectOfProject(ctx context.Context, q queryer, path pathValues) (string, bool, error) {
	return scanProjectKey(q.QueryRow(ctx, `select key, visibility = 'private' from public.projects where key = $1`, path.PathValue("key")))
}

func (s *server) projectOfArtifact(ctx context.Context, q queryer, path pathValues) (string, bool, error) {
	return artifactProject(ctx, q, path.PathValue("id"))
}

func artifactProject(ctx context.Context, q queryer, id string) (string, bool, error) {
	if _, ok := postgresUUID(id); !ok {
		return "", false, nil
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

// isRowID says that value is an id in a spelling that a query may take as it stands. uuid.Parse
// also takes a URN and any two characters around an id, and PostgreSQL refuses both.
func isRowID(value string) bool {
	_, err := uuid.Parse(value)
	_, stored := postgresUUID(value)
	return err == nil && stored
}

func (s *server) projectOfMarkedDocument(ctx context.Context, q queryer, path pathValues) (string, bool, error) {
	if path.PathValue("kind") != "document" {
		return "", false, nil
	}
	return artifactProject(ctx, q, path.PathValue("id"))
}

func (s *server) projectOfAsk(ctx context.Context, q queryer, path pathValues) (string, bool, error) {
	return askProject(ctx, q, path.PathValue("id"))
}

func askProject(ctx context.Context, q queryer, id string) (string, bool, error) {
	id, ok := postgresUUID(id)
	if !ok {
		return "", false, nil
	}
	return scanProjectKey(q.QueryRow(ctx, `
		select coalesce(i.project_key, ar.project_key, ''), coalesce(p.visibility = 'private', false)
		from asks a`+inboxsql.AskedOfPersonJoins+`
		where a.id = $1
	`, id))
}

func (s *server) projectOfComment(ctx context.Context, q queryer, path pathValues) (string, bool, error) {
	return commentProject(ctx, q, path.PathValue("id"))
}

func commentProject(ctx context.Context, q queryer, id string) (string, bool, error) {
	id, ok := postgresUUID(id)
	if !ok {
		return "", false, nil
	}
	return scanProjectKey(q.QueryRow(ctx, `
		select coalesce(i.project_key, ar.project_key, ''), coalesce(p.visibility = 'private', false)
		from comments c
		left join issues i on i.key = c.issue_key
		left join artifacts ar on ar.id = c.artifact_id`+inboxsql.OwnerProjectJoin+`
		where c.id = $1
	`, id))
}

func (s *server) projectOfMessage(ctx context.Context, q queryer, path pathValues) (string, bool, error) {
	return messageProject(ctx, q, path.PathValue("id"))
}

func messageProject(ctx context.Context, q queryer, id string) (string, bool, error) {
	id, ok := postgresUUID(id)
	if !ok {
		return "", false, nil
	}
	return scanProjectKey(q.QueryRow(ctx, `
		select coalesce(i.project_key, ''), coalesce(p.visibility = 'private', false)
		from messages m
		left join issues i on i.key = m.issue_key
		left join projects p on p.key = i.project_key
		where m.id = $1
	`, id))
}

func (s *server) projectOfCheckResult(ctx context.Context, q queryer, path pathValues) (string, bool, error) {
	id, ok := postgresUUID(path.PathValue("id"))
	if !ok {
		return "", false, nil
	}
	return scanProjectKey(q.QueryRow(ctx, `
		select coalesce(i.project_key, ''), coalesce(p.visibility = 'private', false)
		from check_results c
		left join issues i on i.key = c.issue_key
		left join projects p on p.key = i.project_key
		where c.id = $1
	`, id))
}

func checkIssueProject(ctx context.Context, q queryer, caller, checkIssue string) (string, bool, error) {
	project, private, err := issueProject(ctx, q, checkIssue)
	if err != nil {
		return "", false, err
	}
	if project == "" {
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

// parameter). Those are the ids a handler answers 404 or 400 for, and withinProjectScope refuses
func scanProjectKey(row pgx.Row) (string, bool, error) {
	var project string
	var private bool
	if err := row.Scan(&project, &private); err != nil {
		if unaddressed(err) {
			return "", false, nil
		}
		return "", false, err
	}
	return project, private, nil
}

func unaddressed(err error) bool {
	return errors.Is(err, pgx.ErrNoRows) || store.ReadSQLState(err).Is(pgerrcode.InvalidTextRepresentation)
}

// withinProjectScope runs the project check in front of one mutating route's handler. The row's
// class is decided once here, at mount, as withinSessionScope decides its own: a class this
func (s *server) withinProjectScope(route apiRoute, handler http.HandlerFunc) http.HandlerFunc {
	if route.Scope != scopeProject && route.Scope != scopeDeployment {
		return handler
	}
	mounted := route
	return func(w http.ResponseWriter, r *http.Request) {
		covers, scoped := s.callerProject(r)
		if !scoped {
			handler(w, r)
			return
		}
		viewed := r
		if err := s.projectScopeRefusal(r.Context(), s.deps.Store.Pool, covers, resolvedCredential(r.Context()), func(context.Context) (model.Viewer, error) {
			caller, _ := s.brokerCredentialActor(viewed)
			viewed = requestWithViewer(viewed, caller)
			return s.requestViewer(viewed.Context())
		}, &mounted, r); err != nil {
			s.writeHandlerError(w, viewed, err)
			return
		}
		handler(w, viewed)
	}
}

func (s *server) projectScopeRefusal(
	ctx context.Context,
	q queryer,
	callerProject string,
	token *model.Credential,
	viewer func(context.Context) (model.Viewer, error),
	route *apiRoute,
	path pathValues,
) error {
	if callerProject == "" {
		return nil
	}
	switch route.Scope {
	case scopeProject:
	case scopeDeployment:
		return errorf(apicode.ProjectScopeDeployment,
			"this request's credential names project %s, and %s %s belongs to the deployment rather than to a project",
			callerProject, route.Method, route.Pattern)
	default:
		return nil
	}
	delegatedWrite := token != nil && token.Delegated && !route.DelegationRead
	resolve, addressed := s.resolverOf(route.ProjectOf)
	if !addressed {
		return outsideScopeRefusal(callerProject, delegatedWrite)
	}
	reads, err := viewer(ctx)
	if err != nil {
		return err
	}
	credential := access.Credential{Listed: []string{callerProject}, Restricted: (token != nil && token.ResultsOnly) || reads.Restricted || delegatedWrite}
	belongsTo, private, err := resolve(ctx, q, path)
	if err != nil {
		return err
	}
	// (withinSeenTarget). The check does not hide which ids exist, and it does not claim
	if belongsTo == "" || hidesPathTarget(ctx, path) || !access.CredentialCovers(credential, belongsTo, private) {
		return outsideScopeRefusal(callerProject, delegatedWrite)
	}
	if private && readsDocumentByID(*route, documentRowOf(*route)) && !viewerReads(reads, belongsTo) {
		return outsideScopeRefusal(callerProject, delegatedWrite)
	}
	checkProject := ""
	if second := s.secondProjectResolverFor(*route); second != nil {
		var checkPrivate bool
		checkProject, checkPrivate, err = second(ctx, q, path)
		if err != nil {
			return err
		}
		if checkProject == "" || !access.CredentialCovers(credential, checkProject, checkPrivate) {
			return outsideScopeRefusal(callerProject, delegatedWrite)
		}
	}
	if route.HidesRow != nil {
		if route.ProjectOf == projectPathResult {
			found, sees, err := readSightRow(ctx, q, route.ProjectOf, path, reads)
			if err != nil {
				return err
			}
			if !found || !sees {
				return outsideScopeRefusal(callerProject, delegatedWrite)
			}
		} else if !viewerReads(reads, belongsTo) {
			return outsideScopeRefusal(callerProject, delegatedWrite)
		}
	}
	return nil
}

func missingRowV1(string) error { return pgx.ErrNoRows }

// name and an invented one would say something about what exists. withinProjectScope answers it
// (refuseRetractionOfUncoveredCheck), and planStatusChangeUnderLocks answers it for a named issue
// whose project turned private after withinProjectScope, so each answers as for a target that does
func outsideProjectScopeError(covers string) *apiError {
	return errorf(apicode.ProjectScope,
		"this request's credential names project %s, and this write resolves to no project", covers)
}

// withinSessionScope runs the session check in front of one mutating route's handler. A row
func (s *server) withinSessionScope(route apiRoute, handler http.HandlerFunc) http.HandlerFunc {
	if !addressesOneSession(route) {
		return handler
	}
	mounted := route
	return func(w http.ResponseWriter, r *http.Request) {
		proved, _ := s.callerSession(r)
		if err := sessionScopeRefusal(proved, &mounted, r); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		handler(w, r)
	}
}

func sessionScopeRefusal(provedSession string, route *apiRoute, path pathValues) error {
	if !addressesOneSession(*route) || len(route.OAuthScopes) > 0 {
		return nil
	}
	return otherSessionRefusal(provedSession, route, path.PathValue(route.SessionPath))
}

func otherSessionRefusal(provedSession string, route *apiRoute, addressed string) error {
	if provedSession == "" || addressed == provedSession {
		return nil
	}
	return errorf(apicode.SessionScope,
		"this request's credential acts for a session of its own. %s %s writes into session %s. GET /api/v1/whoami names the credential's session",
		route.Method, route.Pattern, addressed)
}

func addressesOneSession(route apiRoute) bool {
	return route.Scope == scopeSession && route.SessionPath != ""
}

// check on writes other than a caller-introspection POST (refuseLimitedToken). On such a
func (s *server) writeNeedsASignedInPerson(route apiRoute, handler http.HandlerFunc) http.HandlerFunc {
	deploysScope, introspection := route.DeploysScope, route.CallerIntrospection
	return func(w http.ResponseWriter, r *http.Request) {
		if err := deploysScopeRefusal(resolvedCredential(r.Context()), deploysScope || introspection, s.deploysRefusal); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		if !introspection {
			if err := signInRefusal(s.brokerCredentialActor(r)); err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
		}
		handler(w, r)
	}
}

func (s *server) signInRequired(r *http.Request) bool {
	return signInRefusal(s.brokerCredentialActor(r)) != nil
}

func signInRefusal(actor model.Actor, broker bool) error {
	if !broker || actor.Owner != nil || actor.Service == nil || writesAsItsService(actor.Credential) || (actor.Credential != nil && actor.Credential.ReadOnly) {
		return nil
	}
	return errorf(apicode.SignInRequired,
		"this request's credential acts for service %s and no person, so there is nobody to "+
			"record this write under; run `agent-secrets login` on this machine and try again",
		*actor.Service)
}

var writingServiceScopes = []string{ciphertoken.ProjectScopeNamed, ciphertoken.ProjectScopePublic, ciphertoken.ProjectScopeDeploys}

func writesAsItsService(credential *model.Credential) bool {
	return credential != nil && slices.Contains(writingServiceScopes, credential.ProjectScope)
}

// withinSessionScope and the handlers behind it, and scopeNoWrite by writing nothing at all.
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
