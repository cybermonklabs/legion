package access

import (
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type projectPrivacyState struct {
	Project  string `json:"project"`
	State    string `json:"state" enum:"public,preparing,private"`
	Revision int64  `json:"revision"`
}

var privacyStoreRefusal = apicode.Refusal{Condition: apicode.PrivacyStoreMissing, Code: apicode.PrivacyStoreRequired}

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
		from projects p left join (
			select revision, state from project_privacy_preparations
			where project_key = $1 order by revision desc limit 1
		) prep on true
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

const ProjectPrivacyStatePattern = "/projects/{key}/privacy-state"
