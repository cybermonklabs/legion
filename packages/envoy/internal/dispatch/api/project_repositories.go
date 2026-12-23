package api

// project_repositories.go is GET /api/v2/access/projects/{key}/repositories, served at /api/v2
// alone: the repositories every issue of a project and its pull requests resolve to
// (refs.ProjectRepositories), which the secrets broker holds the repositories of a GitHub
// credential to (its client is internal/cipher/projectrepos). The list names a private project's
// repositories, so only a verified service-account token whose subject and issuer an entry of
// DISPATCH_PROJECT_REPOSITORY_READERS names reads it (listsServiceAccount). A separate
// list lets the watch record session moves without giving it repository-reader access.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/oidc"
)

// projectRepositoriesPattern is the route's pattern under /api/v2.
const projectRepositoriesPattern = "/access/projects/{key}/repositories"

// projectRepositoriesRoute is the route's mount, as routeName names it.
const projectRepositoriesRoute = http.MethodGet + " /api/v2" + projectRepositoriesPattern

// errServiceTokenOffItsRoute is the same refusal as for a bearer Dispatch does not know.
var errServiceTokenOffItsRoute = errorf(apicode.Unauthorized, "invalid bearer token")

// ServiceSubject identifies a verified service account by subject and issuer name. The issuer
// name is empty for one bare issuer URL. Both fields must match, since two trusted clusters can
// each run a service account of the same name.
type ServiceSubject struct {
	Issuer, Subject string
}

// serviceSubjectList is one list of the verified service-account tokens Dispatch admits: its
// entries, and the routes, as routeName names them, a listed entry's token is admitted on.
type serviceSubjectList struct {
	entries []ServiceSubject
	routes  []string
}

var projectRepositoriesRoutes = []string{projectRepositoriesRoute}

func (s *server) serviceSubjectLists() [3]serviceSubjectList {
	return [...]serviceSubjectList{
		{entries: s.deps.ProjectRepositoryReaders, routes: projectRepositoriesRoutes},
		{entries: s.deps.AccessAccounts, routes: accessAnswerRoutes},
		{entries: s.deps.SessionMoveConsumers, routes: sessionMoveWatchRoutes},
	}
}

func listsAnySubject(lists []serviceSubjectList) bool {
	return slices.ContainsFunc(lists, func(list serviceSubjectList) bool { return len(list.entries) > 0 })
}

// servesServiceToken reports whether a verified service-account token of subject, which issuer
// signed, is accepted on ctx's request under lists. While any list names an entry, a token is
// accepted only as an entry of a list, at that list's routes alone, whichever list it is, so a
// listed subject is held to its own routes whether or not another list names anyone. While no list
// names one, a token of the one bare issuer URL is accepted on every route, as before the lists,
// and a token of a named issuer on none: an actor a write records names its subject alone, so an
// unscoped caller of two trusted clusters would let a service account of one name in either act as
// the other's. A request no mount served, a websocket's, is at no route.
func servesServiceToken(ctx context.Context, lists []serviceSubjectList, issuer, subject string) bool {
	if !listsAnySubject(lists) {
		return issuer == ""
	}
	route := routeName(ctx)
	for _, list := range lists {
		if slices.Contains(list.entries, ServiceSubject{Issuer: issuer, Subject: subject}) && slices.Contains(list.routes, route) {
			return true
		}
	}
	return false
}

// decideServiceToken resolves a request's service-account token before its route does anything,
// and carries the decision as the caller every layer behind it resolves (resolvedCallerKey), so a
// token serviceTokenActor refuses (errServiceTokenOffItsRoute) is refused on a route that never
// resolves its caller, a public one, as on every other: 401 UNAUTHORIZED before anything is read.
// That refusal is the one answer it writes; every other outcome, another refusal included, is the
// route's to answer as it always was. While no list names an entry, or for a request presenting
// no JWT-shaped bearer, it resolves nothing. The paths the router mounts outside the table
// (/healthz, /livez, /readyz, /metrics, /auth/*, the dashboard) read no bearer, so this does not
// reach them; the live socket resolves its caller through serviceTokenActor, which refuses such a
// token there.
func (s *server) decideServiceToken(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if lists := s.serviceSubjectLists(); !listsAnySubject(lists[:]) {
			handler(w, r)
			return
		}
		if token, present := auth.BearerToken(r); !present || !oidc.LooksLikeJWT(token) {
			handler(w, r)
			return
		}
		if presented, _ := s.credentialOf(r); presented != credentialServiceToken {
			handler(w, r)
			return
		}
		actor, human, err := s.optionalActor(r)
		if errors.Is(err, errServiceTokenOffItsRoute) {
			s.writeAuthenticationError(w, r, err)
			return
		}
		decided := resolvedCaller{actor: actor, human: human, err: err}
		handler(w, r.WithContext(context.WithValue(r.Context(), resolvedCallerKey{}, decided)))
	}
}

// projectRepositories is the route's answer. The broker's client reads exactly these two keys,
// each once and in this case, and refuses a body that holds any other or a null list
// (projectrepos.readAnswer); refs.ProjectRepositories answers an empty list, never nil.
type projectRepositories struct {
	Project      string   `json:"project" description:"The project's key, as the path names it."`
	Repositories []string `json:"repositories" nullable:"false" description:"Each repository an issue of the project resolves to, of any status (the issue's own, else the nearest one above it in its project, else the project's default), and the repository of each pull request attributed to one of those issues or linked from one, but a pull request of a fork's parent that Dispatch read through the fork, which adds the parent by no attribution. Each owner/name is in lower case and appears once, sorted byte by byte; the list is empty where none is found."`
}

// projectRepositoryReaderRefusal is the route's refusal of a caller the readers list does not admit.
var projectRepositoryReaderRefusal = apicode.Refusal{Condition: apicode.CallerReadsNoProjectRepositories, Code: apicode.ProjectRepositoryReaderRequired}

// getProjectRepositories answers GET /api/v2/access/projects/{key}/repositories. A caller that
// does not resolve is answered as every route answers it
// (writeAuthenticationError: 401 NO_IDENTITY for a request with no credential), and one that
// resolves to anything but a listed reader 403 PROJECT_REPOSITORY_READER_REQUIRED; neither refusal
// reads anything, and neither names the project. A listed reader is answered 404
// PROJECT_NOT_FOUND for a key no project has, else the list, read in the snapshot that found the
// project.
func (s *server) getProjectRepositories(w http.ResponseWriter, r *http.Request) {
	caller, _, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	if !listsServiceAccount(caller, s.deps.ProjectRepositoryReaders) {
		writeError(w, r, apicode.ProjectRepositoryReaderRequired, "only a verified service-account token whose subject and issuer "+
			"an entry of DISPATCH_PROJECT_REPOSITORY_READERS names reads a project's repositories")
		return
	}
	pool, err := s.readyPool()
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	ctx := r.Context()
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	key := r.PathValue("key")
	var held bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from projects where key = $1)`, key).Scan(&held); err != nil {
		s.writeHandlerError(w, r, fmt.Errorf("read whether project %s is held: %w", key, err))
		return
	}
	if !held {
		s.writeHandlerError(w, r, errProjectNotFound())
		return
	}
	repositories, err := refs.ProjectRepositories(ctx, tx, key)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, projectRepositories{Project: key, Repositories: repositories})
}

// listsServiceAccount requires the verified credential class and an exact subject and issuer match.
func listsServiceAccount(caller model.Actor, subjects []ServiceSubject) bool {
	if caller.Service == nil || caller.Owner != nil || caller.Credential == nil || !caller.Credential.ServiceAccount {
		return false
	}
	return slices.Contains(subjects, ServiceSubject{Issuer: caller.Credential.ServiceAccountIssuer, Subject: *caller.Service})
}
