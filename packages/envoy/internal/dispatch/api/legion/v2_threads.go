package legion

import (
	"net/http"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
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
	s.writeHandoffByID(w, r, id, missing)
}
