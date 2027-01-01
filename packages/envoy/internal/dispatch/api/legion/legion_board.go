package legion

import (
	"errors"

	"net/http"

	apiaccess "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/legion"
)

func (s *Server) getLegionBoard(w http.ResponseWriter, r *http.Request) {
	project, ok := s.legionProject(w, r)
	if !ok {
		return
	}
	scope, err := (&apiaccess.Server{Server: s.Server}).TelemetryScope(r.Context(), r, project)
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
	if !population.Reader.Reads(project) {
		s.WriteHandlerError(w, r, core.ErrProjectNotFound())
		return
	}
	core.WriteJSON(w, http.StatusOK, core.LegionBoardCompute(population, now))
}
