package legion

import (
	"net/http"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var (
	handoffMissingRefusal = apicode.Refusal{Condition: apicode.HandoffMissing, Code: apicode.HandoffNotFound}
)

func (s *Server) getHandoffV2(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	missing := "handoff " + id + " not found"
	if _, err := uuid.Parse(id); err != nil {
		core.WriteError(w, r, apicode.HandoffNotFound, missing)
		return
	}
	s.WriteHandoff(w, r, missing, handoffByIDQuery, id)
}
