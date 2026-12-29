package api

import (
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"errors"

	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/legion"
)

func (s *server) getLegionBoard(w http.ResponseWriter, r *http.Request) {
	project, ok := s.legionProject(w, r)
	if !ok {
		return
	}
	scope, err := s.telemetryScope(r.Context(), r, project)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	now := s.Clock().Now().UTC()
	population, err := s.ReadLegionBoard(r.Context(), project, scope.Visible, now)
	if err != nil {
		if errors.Is(err, legion.ErrNoSettings) {
			core.WriteError(w, r, apicode.LegionNotConfigured, core.LegionNotConfigured(core.RequestAPIVersion(r)))
			return
		}
		s.WriteHandlerError(w, r, err)
		return
	}
	if !core.ViewerReads(population.Reader, project) {
		s.WriteHandlerError(w, r, core.ErrProjectNotFound())
		return
	}
	routing.WriteJSON(w, http.StatusOK, core.LegionBoardCompute(population, now))
}
