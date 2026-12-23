package api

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

const projectRepositoriesPattern = "/access/projects/{key}/repositories"

const projectRepositoriesRoute = http.MethodGet + " /api/v2" + projectRepositoriesPattern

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

type serviceSubjectList struct {
	entries []ServiceSubject
	routes  []string
}

var projectRepositoriesRoutes = []string{projectRepositoriesRoute}

func (s *server) serviceSubjectLists() [2]serviceSubjectList {
	return [2]serviceSubjectList{
		{entries: s.deps.ProjectRepositoryReaders, routes: projectRepositoriesRoutes},
		{entries: s.deps.AccessAccounts, routes: accessAnswerRoutes},
	}
}

func listsAnySubject(lists []serviceSubjectList) bool {
	return slices.ContainsFunc(lists, func(list serviceSubjectList) bool { return len(list.entries) > 0 })
}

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

type projectRepositories struct {
	Project      string   `json:"project" description:"The project's key, as the path names it."`
	Repositories []string `json:"repositories" nullable:"false" description:"Each repository an issue of the project resolves to, of any status (the issue's own, else the nearest one above it in its project, else the project's default), and the repository of each pull request attributed to one of those issues or linked from one, but a pull request of a fork's parent that Dispatch read through the fork, which adds the parent by no attribution. Each owner/name is in lower case and appears once, sorted byte by byte; the list is empty where none is found."`
}

var projectRepositoryReaderRefusal = apicode.Refusal{Condition: apicode.CallerReadsNoProjectRepositories, Code: apicode.ProjectRepositoryReaderRequired}

func (s *server) getProjectRepositories(w http.ResponseWriter, r *http.Request) {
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

// whose subject and issuer (model.Credential.ServiceAccountIssuer) an entry of list names: the
// rule of a project's repositories (Deps.ProjectRepositoryReaders, callerProjectRepositoryReader)
// and of the access answers (Deps.AccessAccounts, callerAccessAccount), whose caller the sight
// gate lets reach any project on a row that marks AccessAccountsReach. Every other caller is none
// whatever service it names: a person's sign-in, a personal token, the shared agent token, a
// session's broker token, the broker token of an account entry that names no person and no
// project, which the covered repositories admit (provesServiceAlone) and whose service is the
// account the entry lists, and the token of a listed subject that another trusted issuer signed.
func listedServiceAccount(caller model.Actor, list []ServiceSubject) bool {
	if caller.Service == nil || caller.Owner != nil || caller.Credential == nil || !caller.Credential.ServiceAccount {
		return false
	}
	return slices.Contains(list, ServiceSubject{Issuer: caller.Credential.ServiceAccountIssuer, Subject: *caller.Service})
}
