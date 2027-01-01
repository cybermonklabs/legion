package legion

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/legionkit"
)

func (s *Server) getHandoff(w http.ResponseWriter, r *http.Request) {
	if !core.RequireUUIDPath(w, r, "handoff", apicode.HandoffIDInput) {
		return
	}
	id := r.PathValue("id")
	s.writeHandoffByID(w, r, id, "handoff "+id+" not found")
}

const handoffByIDQuery = `
		select ` + legionkit.HandoffColumns + `, body from handoffs where id = $1
	`

var seenHandoffByIDQuery = handoffByIDQuery + ` and ` + access.ProjectClause(access.KeyProjectSQL("handoffs.issue_key"), "$2")

func (s *Server) writeHandoffByID(w http.ResponseWriter, r *http.Request, id, missing string) {
	statement, args := core.HeldStatement(r.Context(), handoffByIDQuery, seenHandoffByIDQuery, id)
	legionkit.Of(s.Server).WriteHandoff(w, r, missing, statement, args...)
}
