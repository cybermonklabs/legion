package legion

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func (s *Server) getHandoff(w http.ResponseWriter, r *http.Request) {
	if !core.RequireUUIDPath(w, r, "handoff", apicode.HandoffIDInput) {
		return
	}
	id := r.PathValue("id")
	s.WriteHandoff(w, r, "handoff "+id+" not found", handoffByIDQuery, id)
}

const handoffByIDQuery = `
		select ` + core.HandoffColumns + `, body from handoffs where id = $1
	`
