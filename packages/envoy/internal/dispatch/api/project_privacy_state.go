package api

import (
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	projectPrivacyStatePattern = "/projects/{key}/privacy-state"
	projectPrivacyAckPattern   = projectPrivacyStatePattern + "/acks/{store}"
)

var privacyStoreRoutes = []string{
	http.MethodGet + " /api/v1" + projectPrivacyStatePattern,
	http.MethodGet + " /api/v2" + projectPrivacyStatePattern,
	http.MethodPut + " /api/v1" + projectPrivacyAckPattern,
	http.MethodPut + " /api/v2" + projectPrivacyAckPattern,
}

// PrivacyStores assigns each verified issuer and subject pair to the store it represents.
type PrivacyStores map[ServiceSubject]string

type projectPrivacyState struct {
	Project  string `json:"project"`
	State    string `json:"state" enum:"public,preparing,private"`
	Revision int64  `json:"revision"`
}

type projectPrivacyAckInput struct {
	Revision int64  `json:"revision" required:"true"`
	Held     string `json:"held" required:"true" enum:"held,none"`
}

type projectPrivacyAck struct {
	Project  string `json:"project"`
	Store    string `json:"store"`
	Revision int64  `json:"revision"`
	Held     string `json:"held" enum:"held,none"`
}

var (
	privacyStoreRefusal    = apicode.Refusal{Condition: apicode.PrivacyStoreMissing, Code: apicode.PrivacyStoreRequired}
	privacyRevisionRefusal = apicode.Refusal{Condition: apicode.PrivacyRevisionNotOpen, Code: apicode.PrivacyRevisionStale}
)

func (s *server) privacyStoreOf(r *http.Request) (string, error) {
	caller, _, err := s.optionalActor(r)
	if err != nil {
		return "", err
	}
	if caller.Service == nil || caller.Owner != nil || caller.Credential == nil || !caller.Credential.ServiceAccount {
		return "", nil
	}
	return s.deps.PrivacyStores[ServiceSubject{Issuer: caller.Credential.ServiceAccountIssuer, Subject: *caller.Service}], nil
}

func (s *server) requirePrivacyStore(w http.ResponseWriter, r *http.Request, storeName string) bool {
	name, err := s.privacyStoreOf(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return false
	}
	if name == "" || (storeName != "" && storeName != name) {
		writeError(w, r, apicode.PrivacyStoreRequired, "only a listed privacy store can read privacy state or acknowledge for its own store")
		return false
	}
	return true
}

const latestPrivacyPreparation = `
	select revision, state from project_privacy_preparations
	where project_key = $1 order by revision desc limit 1`

func (s *server) systemPool() (*store.Pool, error) {
	if s.deps.System == nil || s.deps.System.Pool == nil {
		return nil, errorf(apicode.DatabaseUnavailable, "database unavailable")
	}
	return s.deps.System.Pool, nil
}

func (s *server) getProjectPrivacyState(w http.ResponseWriter, r *http.Request) {
	if !s.requirePrivacyStore(w, r, "") {
		return
	}
	pool, err := s.systemPool()
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	answer := projectPrivacyState{Project: r.PathValue("key")}
	err = store.AsOwnerIn(r.Context(), pool, store.OwnerManagesProjectPrivacyState, func(q store.Queryer) error {
		return q.QueryRow(r.Context(), `
			select case
				when p.visibility = 'private' or prep.state = 'committed' then 'private'
				when prep.state = 'preparing' then 'preparing'
				else 'public'
			end, coalesce(prep.revision, 0)
			from projects p left join (`+latestPrivacyPreparation+`) prep on true
			where p.key = $1`, answer.Project).Scan(&answer.State, &answer.Revision)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, r, apicode.ProjectNotFound, "project not found")
		return
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	WriteJSON(w, http.StatusOK, answer)
}

func (s *server) putProjectPrivacyAck(w http.ResponseWriter, r *http.Request) {
	storeName := r.PathValue("store")
	if !s.requirePrivacyStore(w, r, storeName) {
		return
	}
	input := v2Body[projectPrivacyAckInput](r)
	key := r.PathValue("key")
	if input.Held != "held" && input.Held != "none" {
		writeError(w, r, apicode.InvalidBody, "held must be held or none")
		return
	}
	ctx := r.Context()
	pool, err := s.systemPool()
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	var recorded bool
	err = store.AsOwner(ctx, tx, store.OwnerManagesProjectPrivacyState, func(tx pgx.Tx) error {
		if err := store.LockOwner(ctx, tx, store.ProjectOwner(key)); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `
			with current_preparation as (`+latestPrivacyPreparation+`),
			       written as (
			           insert into project_privacy_acks (project_key, revision, store, held, acked_at)
			           select $1, revision, $3, $4, now() from current_preparation
			           where revision = $2 and state = 'preparing'
			           on conflict (project_key, revision, store) do update
			             set held = excluded.held, acked_at = excluded.acked_at
			             where project_privacy_acks.held <> excluded.held
			           returning 1
			       )
			select exists (select 1 from written)
			    or exists (select 1 from current_preparation where revision = $2 and state = 'preparing')`,
			key, input.Revision, storeName, input.Held).Scan(&recorded)
	})
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if !recorded {
		writeError(w, r, apicode.PrivacyRevisionStale, "the revision is not the project's open privacy preparation")
		return
	}
	if err := tx.Commit(ctx); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, projectPrivacyAck{Project: key, Store: storeName, Revision: input.Revision, Held: input.Held})
}
