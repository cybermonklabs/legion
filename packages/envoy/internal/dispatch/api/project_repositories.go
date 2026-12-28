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

var errServiceTokenOffItsRoute = errorf(apicode.Unauthorized, "invalid bearer token")

// ServiceSubject identifies a verified service account by subject and issuer name. The issuer
// name is empty for one bare issuer URL. Both fields must match, since two trusted clusters can
// each run a service account of the same name.
type ServiceSubject struct {
	Issuer, Subject string
}

// serviceList names the service-account setting whose subjects a verified service-account token
// may call a route as (servesServiceToken), as a fact of the route's caller kind
// (callerKindFacts.services). Its zero value names none, so while any setting names a subject, such
// a token is refused on the route.
type serviceList int

const (
	serviceListNone serviceList = iota
	// serviceListProjectRepositoryReaders is DISPATCH_PROJECT_REPOSITORY_READERS.
	serviceListProjectRepositoryReaders
	// serviceListAccessAccounts is DISPATCH_ACCESS_ACCOUNTS.
	serviceListAccessAccounts
	// serviceListPrivacyStores is DISPATCH_PRIVACY_STORES, whose routes admit only a listed store's
	// token even while no setting names a subject.
	serviceListPrivacyStores
	// serviceListSessionMoveConsumers is DISPATCH_SESSION_MOVE_CONSUMERS.
	serviceListSessionMoveConsumers
	serviceListCount
)

type serviceSubjectList struct {
	entries       []ServiceSubject
	stores        PrivacyStores
	heldWhenEmpty bool
}

type serviceSubjectLists [serviceListCount]serviceSubjectList

func (s *server) serviceSubjectLists() serviceSubjectLists {
	return serviceSubjectLists{
		serviceListProjectRepositoryReaders: {entries: s.deps.ProjectRepositoryReaders},
		serviceListAccessAccounts:           {entries: s.deps.AccessAccounts},
		serviceListPrivacyStores:            {stores: s.deps.PrivacyStores, heldWhenEmpty: true},
		serviceListSessionMoveConsumers:     {entries: s.deps.SessionMoveConsumers},
	}
}

func (lists *serviceSubjectLists) anySubject() bool {
	return slices.ContainsFunc(lists[:], func(list serviceSubjectList) bool { return len(list.entries) > 0 || len(list.stores) > 0 })
}

func servesServiceToken(served serviceList, lists serviceSubjectLists, issuer, subject string) bool {
	list := lists[served]
	if !lists.anySubject() && !list.heldWhenEmpty {
		return issuer == ""
	}
	pair := ServiceSubject{Issuer: issuer, Subject: subject}
	return slices.Contains(list.entries, pair) || list.stores[pair] != ""
}

func (s *server) decideServiceToken(served serviceList, handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if lists := s.serviceSubjectLists(); !lists.anySubject() && !lists[served].heldWhenEmpty {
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

func listsServiceAccount(caller model.Actor, subjects []ServiceSubject) bool {
	if caller.Service == nil || caller.Owner != nil || caller.Credential == nil || !caller.Credential.ServiceAccount {
		return false
	}
	return slices.Contains(subjects, ServiceSubject{Issuer: caller.Credential.ServiceAccountIssuer, Subject: *caller.Service})
}
