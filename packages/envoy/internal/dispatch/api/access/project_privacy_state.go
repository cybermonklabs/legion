package access

import (
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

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

const latestPrivacyPreparation = `
	select revision, state from project_privacy_preparations
	where project_key = $1 order by revision desc limit 1`

func (s *Server) getProjectPrivacyState(w http.ResponseWriter, r *http.Request) {
	pool, err := s.ReadyPool()
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	answer := projectPrivacyState{Project: r.PathValue("key")}
	err = pool.QueryRow(r.Context(), `
		select case
			when p.visibility = 'private' or prep.state = 'committed' then 'private'
			when prep.state = 'preparing' then 'preparing'
			else 'public'
		end, coalesce(prep.revision, 0)
		from projects p left join (`+latestPrivacyPreparation+`) prep on true
		where p.key = $1`, answer.Project).Scan(&answer.State, &answer.Revision)
	if errors.Is(err, pgx.ErrNoRows) {
		core.WriteError(w, r, apicode.ProjectNotFound, "project not found")
		return
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	routing.WriteJSON(w, http.StatusOK, answer)
}

func (s *Server) putProjectPrivacyAck(w http.ResponseWriter, r *http.Request) {
	storeName := r.PathValue(core.ProjectPrivacyStorePath)
	input := core.V2Body[projectPrivacyAckInput](r)
	key := r.PathValue("key")
	if input.Held != "held" && input.Held != "none" {
		core.WriteError(w, r, apicode.InvalidBody, "held must be held or none")
		return
	}
	ctx := r.Context()
	pool, err := s.ReadyPool()
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	if err := store.LockOwner(ctx, tx, store.ProjectOwner(key)); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	var recorded bool
	err = tx.QueryRow(ctx, `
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
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if !recorded {
		core.WriteError(w, r, apicode.PrivacyRevisionStale, "the revision is not the project's open privacy preparation")
		return
	}
	if err := tx.Commit(ctx); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, projectPrivacyAck{Project: key, Store: storeName, Revision: input.Revision, Held: input.Held})
}

const (
	ProjectPrivacyStatePattern = "/projects/{key}/privacy-state"

	ProjectPrivacyAckPattern = ProjectPrivacyStatePattern + "/acks/{" + core.ProjectPrivacyStorePath + "}"
)
