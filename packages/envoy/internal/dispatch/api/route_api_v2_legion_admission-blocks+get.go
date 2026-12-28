package api

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/legion"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/legion/admission-blocks", Caller: callerRule{Kind: callerUnscoped}, Versions: onlyV2,
		Sight:    sightUntilPrivate,
		Resource: "admission-blocks", Kind: kindReport, Read: readNoHistory,
		Description: "List every project that has a Legion daemon setting, by project key. Each entry carries the newest admission block Dispatch stored and its observation time. Both are null if Dispatch has no block. A block carries the daemon's rank where the daemon supplied one. A project-scoped credential is refused 403 PROJECT_SCOPE.",
		Handler:     s.getLegionAdmissionBlocks,
		Shape:       routeShape{Status: http.StatusOK, Response: legionAdmissionBlocksResponse{}},
		Refusals: []apicode.Refusal{
			undeclaredKeyRefusal,
			{Condition: apicode.AdmissionBlocksScoped, Code: apicode.ProjectScope},
		},
	}
})

type legionAdmissionBlocksResponse struct {
	Projects []legion.AdmissionBlock `json:"projects" nullable:"false"`
}

func (s *server) getLegionAdmissionBlocks(w http.ResponseWriter, r *http.Request) {
	pool, err := s.readyPool()
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	projects, err := legion.ListAdmissionBlocks(r.Context(), pool)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, legionAdmissionBlocksResponse{Projects: projects})
}
