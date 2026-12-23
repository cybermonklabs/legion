package api

// project_repositories.go is GET /api/v2/access/projects/{key}/repositories, served at /api/v2
// alone: the repositories every issue of a project and its pull requests resolve to
// (refs.ProjectRepositories), which the secrets broker holds the repositories of a GitHub
// credential to (its client is internal/cipher/projectrepos). The list names a private project's
// repositories, so only a verified service-account token whose subject and issuer an entry of
// DISPATCH_PROJECT_REPOSITORY_READERS names reads it (readsProjectRepositories). While that setting
// or DISPATCH_ACCESS_ACCOUNTS lists any entry, a verified service-account token is accepted as a
// listed reader on this route, and as an entry DISPATCH_ACCESS_ACCOUNTS lists on the access answers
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
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/oidc"
)

// projectRepositoriesPattern is the route's pattern under /api/v2.
const projectRepositoriesPattern = "/access/projects/{key}/repositories"

// projectRepositoriesRoute is the route's one mount, by the name routeName gives a request's
// route: the one route a reader's service-account token is accepted on while a reader is listed.
const projectRepositoriesRoute = http.MethodGet + " /api/v2" + projectRepositoriesPattern

// errServiceTokenOffItsRoute is serviceTokenActor's refusal, while any list names an entry, of a
// verified service-account token that servesServiceToken does not accept on the request's route:
// the answer a bearer Dispatch does not know gets, so the token reads as no credential at all. It
// is one value, which decideServiceToken knows it by.
var errServiceTokenOffItsRoute = errorf(apicode.Unauthorized, "invalid bearer token")

// ServiceSubject is one entry of a list of the verified service-account tokens a route admits, as
// cmd/dispatch reads DISPATCH_PROJECT_REPOSITORY_READERS and DISPATCH_ACCESS_ACCOUNTS: the subject
// a token carries, and the name DISPATCH_OIDC_ISSUER gives the issuer that signed it, empty for its
// one bare issuer URL. A subject is one service account only beside its issuer: two trusted
// clusters can each run a service account of one name, and a token matches the entry only when
// both are its own.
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

// serviceSubjectLists are the lists of verified service-account tokens this server admits, a row
// for each list setting: DISPATCH_PROJECT_REPOSITORY_READERS at projectRepositoriesRoutes, and
// DISPATCH_ACCESS_ACCOUNTS at accessAnswerRoutes. Another list setting is a row of its own, its
// entries read by cmd/dispatch's serviceSubjects. In a deployment the first two are two accounts:
// the reader is cipherd (system:serviceaccount:cipher:cipherd) and the access account is the
// secrets broker's, so without a row of its own, listing a reader would refuse the broker's token
// on its own answers.
func (s *server) serviceSubjectLists() [2]serviceSubjectList {
	return [2]serviceSubjectList{
		{entries: s.deps.ProjectRepositoryReaders, routes: projectRepositoriesRoutes},
		{entries: s.deps.AccessAccounts, routes: accessAnswerRoutes},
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

// projectRepositoryReaderRefusal is the route's refusal of a caller that readsProjectRepositories
// does not admit.
var projectRepositoryReaderRefusal = apicode.Refusal{Condition: apicode.CallerReadsNoProjectRepositories, Code: apicode.ProjectRepositoryReaderRequired}

// getProjectRepositories answers GET /api/v2/access/projects/{key}/repositories. A caller that
// does not resolve is answered as every route answers it
// (writeAuthenticationError: 401 NO_IDENTITY for a request with no credential), and one that
// resolves to anything but a listed reader 403 PROJECT_REPOSITORY_READER_REQUIRED; neither refusal
// reads anything, and neither names the project. A listed reader is answered 404
// PROJECT_NOT_FOUND for a key no project has, else the list (readProjectRepositories): from
// issue_resolved once the server reads its fill done (issueResolvedFilled), read before the
// transaction begins, and by the walk of each issue's chain until then.
func (s *server) getProjectRepositories(w http.ResponseWriter, r *http.Request) {
	caller, _, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	if !readsProjectRepositories(caller, s.deps.ProjectRepositoryReaders) {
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
	key := r.PathValue("key")
	repositories, err := readProjectRepositories(ctx, pool, key, s.issueResolvedFilled(ctx))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, projectRepositories{Project: key, Repositories: repositories})
}

// readProjectRepositories reads whether a project of key is held and, for one that is, its
// repositories (refs.ProjectRepositories), in one transaction, so the list is read in the
// snapshot that found the project. The transaction's BEGIN carries the read's bounds
// (refs.ProjectRepositoriesBegin), so they are in force before the project's row is read.
func readProjectRepositories(ctx context.Context, pool *store.Pool, key string, filled bool) ([]string, error) {
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{BeginQuery: refs.ProjectRepositoriesBegin})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	var held bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from projects where key = $1)`, key).Scan(&held); err != nil {
		return nil, fmt.Errorf("read whether project %s is held: %w", key, err)
	}
	if !held {
		return nil, errProjectNotFound()
	}
	return refs.ProjectRepositories(ctx, tx, key, filled)
}

// readsProjectRepositories is the route's caller rule: a verified service-account token, as
// serviceTokenActor resolves it (a Service, no Owner and model.Credential.ServiceAccount set),
// whose subject and issuer (model.Credential.ServiceAccountIssuer) an entry of readers names.
// Every other caller is refused whatever service it names: a person's sign-in, a personal token,
// the shared agent token, a session's broker token, the broker token of an account entry that
// names no person and no project, which the covered repositories admit (provesServiceAlone) and
// whose service is the account the entry lists, a subject readers may hold for its verified token,
// and the token of a listed subject that another trusted issuer signed.
func readsProjectRepositories(caller model.Actor, readers []ServiceSubject) bool {
	if caller.Service == nil || caller.Owner != nil || caller.Credential == nil || !caller.Credential.ServiceAccount {
		return false
	}
	return slices.Contains(readers, ServiceSubject{Issuer: caller.Credential.ServiceAccountIssuer, Subject: *caller.Service})
}
