package api

// Each check runs in one place — withinProjectScope, which register wraps around every mutating
// route after the caller is resolved and before the handler, and the caller gate of a
// callerOwnSession route, which holds the session its path names to the session the credential
// proved (gateCallerRule, refusesSessionOtherThanProved) — rather than in each of the seventy
// routes that write. Two things make a pre-handler read sound, and both were read out of the tree
// rather than assumed:
//     but a caller-introspection route, every other write among them (refuseLimitedToken,
// check gives every other caller (withinSeenDocument); and so do an ask and an issue the
// hidden-target layer outside marked (withinSeenTarget), which answer as an id no ask has and a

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

// brokerCredentialActor reads the caller the route's caller gate admitted before deciding whether
// the request presents a broker token: a missing admitted caller is the server's own fault, not a
// credential that names no project or proves no session (errNoAdmittedCaller). Every other
// credential answers false because only a broker-issued token names a project or proves a session.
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

type projectResolver func(ctx context.Context, q queryer, r *http.Request) (project string, private bool, err error)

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
	switch {
	case addresses(pattern, "/issues/{key}"):
		return projectPathIssue
	case addresses(pattern, "/projects/{key}"):
		return projectPathProject
	case addresses(pattern, "/artifacts/{id}"):
		return projectPathArtifact
	case addresses(pattern, "/asks/{id}"):
		return projectPathAsk
	case addresses(pattern, "/comments/{id}"):
		return projectPathComment
	case addresses(pattern, "/messages/{id}"):
		return projectPathMessage
	case addresses(pattern, "/results/{id}"):
		return projectPathResult
	case pattern == "/agents/{session_id}/artifacts":
		return projectPathSession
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

func (s *server) projectOfIssue(ctx context.Context, q queryer, r *http.Request) (string, bool, error) {
	return issueProject(ctx, q, r.PathValue("key"))
}

func issueProject(ctx context.Context, q queryer, key string) (project string, private bool, err error) {
	return scanProjectKey(q.QueryRow(ctx, `
		select i.project_key, p.visibility = 'private'
		from public.issues i
		join public.projects p on p.key = i.project_key
		where i.key = $1
	`, key))
}

func (s *server) projectOfProject(ctx context.Context, q queryer, r *http.Request) (string, bool, error) {
	return scanProjectKey(q.QueryRow(ctx, `select key, visibility = 'private' from public.projects where key = $1`, r.PathValue("key")))
}

func (s *server) projectOfArtifact(ctx context.Context, q queryer, r *http.Request) (string, bool, error) {
	return artifactProject(ctx, q, r.PathValue("id"))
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

func (s *server) projectOfMarkedDocument(ctx context.Context, q queryer, r *http.Request) (string, bool, error) {
	if r.PathValue("kind") != "document" {
		return "", false, nil
	}
	return artifactProject(ctx, q, r.PathValue("id"))
}

func (s *server) projectOfAsk(ctx context.Context, q queryer, r *http.Request) (string, bool, error) {
	return askProject(ctx, q, r.PathValue("id"))
}

func askProject(ctx context.Context, q queryer, id string) (string, bool, error) {
	return scanProjectKey(q.QueryRow(ctx, `
		select coalesce(i.project_key, ar.project_key, ''), coalesce(p.visibility = 'private', false)
		from asks a`+inboxsql.AskedOfPersonJoins+`
		where a.id = $1
	`, id))
}

func (s *server) projectOfComment(ctx context.Context, q queryer, r *http.Request) (string, bool, error) {
	return commentProject(ctx, q, r.PathValue("id"))
}

func commentProject(ctx context.Context, q queryer, id string) (string, bool, error) {
	return scanProjectKey(q.QueryRow(ctx, `
		select coalesce(i.project_key, ar.project_key, ''), coalesce(p.visibility = 'private', false)
		from comments c
		left join issues i on i.key = c.issue_key
		left join artifacts ar on ar.id = c.artifact_id`+inboxsql.OwnerProjectJoin+`
		where c.id = $1
	`, id))
}

func (s *server) projectOfMessage(ctx context.Context, q queryer, r *http.Request) (string, bool, error) {
	return messageProject(ctx, q, r.PathValue("id"))
}

func messageProject(ctx context.Context, q queryer, id string) (string, bool, error) {
	return scanProjectKey(q.QueryRow(ctx, `
		select coalesce(i.project_key, ''), coalesce(p.visibility = 'private', false)
		from messages m
		left join issues i on i.key = m.issue_key
		left join projects p on p.key = i.project_key
		where m.id = $1
	`, id))
}

func (s *server) projectOfCheckResult(ctx context.Context, q queryer, r *http.Request) (string, bool, error) {
	return scanProjectKey(q.QueryRow(ctx, `
		select coalesce(i.project_key, ''), coalesce(p.visibility = 'private', false)
		from check_results c
		left join issues i on i.key = c.issue_key
		left join projects p on p.key = i.project_key
		where c.id = $1
	`, r.PathValue("id")))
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
// class is decided once here, at mount: a class this check does not cover returns the handler
// unchanged, so no route it leaves alone pays for it.
//
// The project a credential names is read from the caller the route's caller gate admitted
// (brokerCredentialActor), and a request that carries none is answered 500 before any decision
// (errNoAdmittedCaller), never taken for a credential that names no project. The check runs on writes
// alone, inside the gate's scope part, and no write admits a request with no credential
// (callerRuleRefusals), so every request that reaches it passed the gate.
func (s *server) withinProjectScope(route apiRoute, handler http.HandlerFunc) http.HandlerFunc {
	switch route.Scope {
	case scopeProject:
		resolve, addressed := s.resolverOf(route.ProjectOf)
		second := s.secondProjectResolverFor(route)
		namesDocumentByID := readsDocumentByID(route, documentRowOf(route))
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
			// file comment says, except on a route that its own project alone reaches
			// (routeRow.OwnProjectOnly).
			resultsOnly := caller.Credential != nil && caller.Credential.ResultsOnly
			delegated := caller.Credential != nil && caller.Credential.Delegated && !route.DelegationRead
			credential := access.Credential{Listed: []string{covers}, Restricted: resultsOnly || viewer.Restricted || delegated || route.OwnProjectOnly}
			belongsTo, private, err := resolve(r.Context(), s.deps.Store.Pool, r)
			if err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
			// (withinSeenTarget). The check does not hide which ids exist, and it does not claim
			if belongsTo == "" || hidesPathTarget(r) || !access.CredentialCovers(credential, belongsTo, private) {
				s.writeHandlerError(w, r, projectScopeRefusal(r, route, covers))
				return
			}
			if namesDocumentByID && private && !viewerReads(viewer, belongsTo) {
				s.writeHandlerError(w, r, projectScopeRefusal(r, route, covers))
				return
			}
			if second != nil {
				checkProject, checkPrivate, err := second(r.Context(), s.deps.Store.Pool, r)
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
		// A write that belongs to the calling session (scopeSession: the caller gate holds the
		// session its path names to the one the credential proved where its rule is
		// callerOwnSession, and a callerPerson or callerPersonApprove row writes into another
		// session by design), the issue create and the going request, whose project each handler
		// reads from the body (scopeProjectInBody), and a row that writes nothing at all
		// (scopeNoWrite).
		return handler
	}
}

// name and an invented one would say something about what exists. withinProjectScope answers it
// (refuseRetractionOfUncoveredCheck), and planStatusChangeUnderLocks answers it for a named issue
// whose project turned private after withinProjectScope, so each answers as for a target that does
func outsideProjectScopeError(covers string) *apiError {
	return errorf(apicode.ProjectScope,
		"this request's credential names project %s, and this write resolves to no project", covers)
}

// refusesSessionOtherThanProved holds one session a route's write goes into, addressed, to the
// session the caller's credential proved: it answers 403 SESSION_SCOPE and reports true when the
// credential proved a session other than addressed, and otherwise writes nothing and reports
// false. The refusal names the route and addressed, which the request itself names, and not the
// session the credential proved, which only the token carries: it points the caller at GET
// /api/v1/whoami, which names that session, as the ACTOR_SESSION_MISMATCH refusals do
// (bearerSessionActor). A credential that proves no session (callerSession) is held to none: a
// cookie, a personal token or the shared token names the session it writes as in the body, where
// a route needs one. Two places hold a session to it. The caller gate of a callerOwnSession route
// holds the session its path names (addressesOneSession), from the raw path value, before
// anything looks it up (gateCallerRule). gateV2Authorities holds each session a /api/v2 body
// names (sessionAddressing), whatever OAuth scopes the row's caller rule implies: the agent marks
// of PATCH /api/v2/me/marks/{kind}/{id} and PATCH /api/v2/me/marks need the person scope, and a
// broker token of one session that holds it is still refused 403 SESSION_SCOPE for another
// session's agent mark.
// register refuses a row whose path names a session and whose rule is neither of those nor
// callerOwnSession (callerRuleRefusals), so no such row is left to no session check.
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

// It runs on every write just inside the scope part of the route's caller gate and the login
// check (routeLayers), and outside the rest of the gate, so a route whose rule refuses such a
// token for the session its path names, for being no browser or no daemon, answers it this
// refusal first, as a route whose rule refuses nothing does.
//
// check on writes other than a caller-introspection POST (refuseLimitedToken). On such a
func (s *server) writeNeedsASignedInPerson(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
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

// and getMeV2 answer: whether r presents a broker-issued token, as the route's caller gate
// admitted it, that may write, and names a service and no person, and whose project scope is not
// one under which such a token writes as its service (writesAsItsService), which is a machine
// nobody has signed in on, and the service that token names. Every other caller answers false: a
// credential that is no broker token, one that names a person, a job's token and an account
// entry's token naming no person, whose writes are recorded under their service, and a read-only
// token, whatever it names. The limited-token gate answers 403 READ_ONLY_TOKEN before the write
// layers on any write except a caller-introspection POST, where a read-only token can reach those
// layers and this function returns false. Whoami lists read among the token's scopes rather than
// telling it a person must sign in.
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

var writingServiceScopes = []string{ciphertoken.ProjectScopeNamed, ciphertoken.ProjectScopePublic}

func writesAsItsService(credential *model.Credential) bool {
	return credential != nil && slices.Contains(writingServiceScopes, credential.ProjectScope)
}

// decided: scopeDeployment and scopeProjectInBody by the class itself, scopeSession by the caller
// gate of its rule and the handlers behind it, and scopeNoWrite by writing nothing at all.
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
