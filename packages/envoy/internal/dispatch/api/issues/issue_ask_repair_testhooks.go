//go:build testhooks

package issues

import (
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type askRepairHookAnswer struct {
	Opened []string `json:"opened"`
}

func (s *Server) repairIssueAsksHook(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	if err := s.RefuseMissingIssueOnPool(r.Context(), key); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	answer := askRepairHookAnswer{Opened: []string{}}
	if _, err := issuekit.Of(s.Server).RepairIssueAsksOf(r.Context(), key, func(tx pgx.Tx, restored []string, appended []model.Event) error {
		answer.Opened = append([]string{}, restored...)
		return core.HandOver(w, r, tx, core.WriteAnswer{Status: http.StatusOK, Body: answer, Events: appended})
	}); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, answer)
}
