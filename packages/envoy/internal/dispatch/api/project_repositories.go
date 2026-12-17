package api

// project_repositories.go is GET /api/v2/access/projects/{key}/repositories, served at /api/v2
// alone: the repositories every issue of a project and its pull requests resolve to
// (refs.ProjectRepositories), which the secrets broker holds the repositories of a GitHub
// credential to (its client is internal/cipher/projectrepos). The list names a private project's
// repositories, so only a verified service-account token whose subject
// DISPATCH_PROJECT_REPOSITORY_READERS lists reads it (readsProjectRepositories). While the
// setting lists any subject, a verified service-account token is accepted as a listed subject on
// this route, and as a subject DISPATCH_ACCESS_ACCOUNTS lists on the access answers
// (accessAnswerRoutes), and nowhere else: every route of the table, and the live socket, refuses
// any other as a credential Dispatch does not know (serviceTokenActor, decideServiceToken).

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

// projectRepositoriesRoute is the route's one mount, by the name routeName gives a request's
// route: the one route a reader's service-account token is accepted on while a reader is listed.
const projectRepositoriesRoute = http.MethodGet + " /api/v2" + projectRepositoriesPattern

// errServiceTokenOffItsRoute is serviceTokenActor's refusal, while a reader is listed, of a
// verified service-account token that servesServiceToken does not accept on the request's route:
// the answer a bearer Dispatch does not know gets, so the token reads as no credential at all. It
// is one value, which decideServiceToken knows it by.
var errServiceTokenOffItsRoute = errorf(apicode.Unauthorized, "invalid bearer token")

// servesServiceToken reports whether a verified service-account token of subject is accepted on
// ctx's request under readers and accessAccounts (DISPATCH_PROJECT_REPOSITORY_READERS and
// DISPATCH_ACCESS_ACCOUNTS): every one where no reader is listed, as before the setting; and,
// where one is, a listed reader's at projectRepositoriesRoute, and a listed access account's at
// the access answers it reads (accessAnswerRoutes), alone. In a deployment these are two
// accounts: the reader is cipherd (system:serviceaccount:cipher:cipherd) and the access account is
// the secrets broker's, so without the second clause, listing a reader would refuse the broker's
// token on its own answers. A request no mount served, a websocket's, is at no route.
func servesServiceToken(ctx context.Context, readers, accessAccounts []string, subject string) bool {
	if len(readers) == 0 {
		return true
	}
	route := routeName(ctx)
	return slices.Contains(readers, subject) && route == projectRepositoriesRoute ||
		slices.Contains(accessAccounts, subject) && slices.Contains(accessAnswerRoutes, route)
}

// decideServiceToken resolves a request's service-account token before its route does anything,
// and carries the decision as the caller every layer behind it resolves (resolvedCallerKey), so a
// token serviceTokenActor refuses (errServiceTokenOffItsRoute) is refused on a route that never
// resolves its caller, a public one, as on every other: 401 UNAUTHORIZED before anything is read.
// That refusal is the one answer it writes; every other outcome, another refusal included, is the
// route's to answer as it always was. With no reader listed, or a request presenting no
// JWT-shaped bearer, it resolves nothing. The paths the router mounts outside the table
// (/healthz, /livez, /metrics, /auth/*, the dashboard) read no bearer, so this does not reach them; the
// live socket resolves its caller through serviceTokenActor, which refuses such a token there.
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
	Repositories []string `json:"repositories" nullable:"false" description:"Each repository an issue of the project resolves to, of any status (the issue's own, else the nearest one above it in its project, else the project's default), and the repository of each pull request attributed to one of those issues or linked from one. Each owner/name is in lower case and appears once, sorted byte by byte; the list is empty where none is found."`
}

// projectRepositoryReaderRefusal is the route's refusal of a caller that readsProjectRepositories
// does not admit.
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
