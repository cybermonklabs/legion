package api

// project_repositories.go is GET /api/v2/access/projects/{key}/repositories, which its one row
// serves at /api/v1/access/projects/{key}/repositories too: the repositories every issue of a
// project resolves to (refs.ProjectRepositories), which the secrets broker holds the repositories
// of a GitHub credential to (its client is internal/cipher/projectrepos). The list names a private
// project's repositories, so only a verified service-account token whose subject
// DISPATCH_PROJECT_REPOSITORY_READERS lists reads it (readsProjectRepositories), and that token
// reads nothing else: every other route refuses it as a credential Dispatch does not know
// (serviceTokenActor, decideServiceToken).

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

// projectRepositoriesPattern is the route's pattern under each version's prefix.
const projectRepositoriesPattern = "/access/projects/{key}/repositories"

// projectRepositoriesRoutes are the route's two mounts, by the name routeName gives a request's
// route: the only routes a listed reader's token is accepted on.
var projectRepositoriesRoutes = [...]string{
	http.MethodGet + " /api/v1" + projectRepositoriesPattern,
	http.MethodGet + " /api/v2" + projectRepositoriesPattern,
}

// errReaderOffItsRoute is serviceTokenActor's refusal of a listed reader's token on any request
// but one of projectRepositoriesRoutes: the answer a bearer Dispatch does not know gets, so the
// token reads as no credential at all wherever it is not the reader's. It is one value, which
// decideServiceToken knows it by.
var errReaderOffItsRoute = errorf(apicode.Unauthorized, "invalid bearer token")

// readerAdmittedAt reports whether ctx's request was mounted at one of projectRepositoriesRoutes.
// A request no mount served, a websocket's, is at neither.
func readerAdmittedAt(ctx context.Context) bool {
	return slices.Contains(projectRepositoriesRoutes[:], routeName(ctx))
}

// decideServiceToken resolves a request's service-account token before its route does anything,
// and carries the decision as the caller every layer behind it resolves (resolvedCallerKey), so a
// listed reader's token is refused on a route that never resolves its caller, a public one, as
// on every other: 401 UNAUTHORIZED before anything is read (errReaderOffItsRoute). That refusal is
// the one answer it writes; every other outcome, another refusal included, is the route's to
// answer as it always was. With no reader listed, or a request presenting no JWT-shaped bearer, it
// resolves nothing.
func (s *server) decideServiceToken(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if len(s.deps.ProjectRepositoryReaders) == 0 {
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
		if errors.Is(err, errReaderOffItsRoute) {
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
	Repositories []string `json:"repositories" nullable:"false" description:"Each repository an issue of the project resolves to, of any status: the issue's own, else the nearest one above it in its project, else the project's default. Each owner/name is in lower case and appears once, sorted byte by byte; the list is empty where no issue resolves to one."`
}

// projectRepositoryReaderRefusal is the route's refusal of a caller that readsProjectRepositories
// does not admit.
var projectRepositoryReaderRefusal = apicode.Refusal{Condition: apicode.CallerReadsNoProjectRepositories, Code: apicode.ProjectRepositoryReaderRequired}

// getProjectRepositories answers GET /api/v2/access/projects/{key}/repositories and its /api/v1
// path. A caller that does not resolve is answered as every route answers it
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
	if !readsProjectRepositories(caller, s.deps.ProjectRepositoryReaders) {
		writeError(w, r, apicode.ProjectRepositoryReaderRequired, "only a verified service-account token whose subject "+
			"DISPATCH_PROJECT_REPOSITORY_READERS lists reads a project's repositories")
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

// readsProjectRepositories is the route's caller rule: a verified service-account token, as
// serviceTokenActor resolves it (a Service, no Owner and model.Credential.ServiceAccount set),
// whose subject readers lists. Every other caller is refused whatever service it names: a
// person's sign-in, a personal token, the shared agent token, a session's broker token, and the
// broker token of an account entry that names no person and no project, which the covered
// repositories admit (provesServiceAlone) and whose service is the account the entry lists, a
// subject readers may hold for its verified token.
func readsProjectRepositories(caller model.Actor, readers []string) bool {
	if caller.Service == nil || caller.Owner != nil || caller.Credential == nil || !caller.Credential.ServiceAccount {
		return false
	}
	return slices.Contains(readers, *caller.Service)
}
