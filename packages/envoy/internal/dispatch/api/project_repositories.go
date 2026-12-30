package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/auth"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/oidc"
)

func (s *server) decideServiceToken(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if lists := s.ServiceSubjectLists(); !lists.AnySubject() && !lists[core.MountedServiceList(r.Context())].HeldWhenEmpty {
			handler(w, r)
			return
		}
		if token, present := auth.BearerToken(r); !present || !oidc.LooksLikeJWT(token) {
			handler(w, r)
			return
		}
		if presented, _ := s.CredentialOf(r); presented != core.CredentialServiceToken {
			handler(w, r)
			return
		}
		actor, human, err := s.OptionalActor(r)
		if errors.Is(err, core.ErrServiceTokenOffItsRoute) {
			s.WriteAuthenticationError(w, r, err)
			return
		}
		decided := core.ResolvedCaller{Actor: actor, Human: human, Err: err}
		handler(w, r.WithContext(context.WithValue(r.Context(), core.ResolvedCallerKey{}, decided)))
	}
}

type projectRepositories struct {
	Project      string   `json:"project" description:"The project's key, as the path names it."`
	Repositories []string `json:"repositories" nullable:"false" description:"Each repository an issue of the project resolves to, of any status (the issue's own, else the nearest one above it in its project, else the project's default), and the repository of each pull request attributed to one of those issues or linked from one, but a pull request of a fork's parent that Dispatch read through the fork, which adds the parent by no attribution. Each owner/name is in lower case and appears once, sorted byte by byte; the list is empty where none is found."`
}

var projectRepositoryReaderRefusal = apicode.Refusal{Condition: apicode.CallerReadsNoProjectRepositories, Code: apicode.ProjectRepositoryReaderRequired}

func (s *server) getProjectRepositories(w http.ResponseWriter, r *http.Request) {
	pool, err := s.ReadyPool()
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	ctx := r.Context()
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	key := r.PathValue("key")
	var held bool
	var repositories []string
	if err := store.AsOwnerIn(ctx, tx, store.OwnerReadsProjectRepositories, func(q store.Queryer) error {
		if err := q.QueryRow(ctx, `select exists (select 1 from projects where key = $1)`, key).Scan(&held); err != nil {
			return fmt.Errorf("read whether project %s is held: %w", key, err)
		}
		if !held {
			return nil
		}
		var err error
		repositories, err = refs.ProjectRepositories(ctx, q, key)
		return err
	}); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if !held {
		s.WriteHandlerError(w, r, core.ErrProjectNotFound())
		return
	}
	core.WriteJSON(w, http.StatusOK, projectRepositories{Project: key, Repositories: repositories})
}
