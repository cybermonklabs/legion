package api

import (
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/legion/admission-blocks", Auth: authAny, Versions: onlyV2,
		Sight:    sightFiltered,
		Resource: "admission-blocks", Kind: kindReport, Read: readNoHistory,
		Description: "List every project the caller sees that has a Legion daemon setting, by project key. Each entry carries the newest admission block Dispatch stored and its observation time. Both are null if Dispatch has no block. A block carries the daemon's rank where the daemon supplied one. A project-scoped credential is refused 403 PROJECT_SCOPE.",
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

// getLegionAdmissionBlocks answers the admission block of every project with a Legion daemon
// setting that the caller sees (viewerSeesProject), so a private project's daemon is no row for a
// caller not on it.
func (s *server) getLegionAdmissionBlocks(w http.ResponseWriter, r *http.Request) {
	_, viewer, ok := s.actingViewer(w, r)
	if !ok {
		return
	}
	if _, scoped := s.callerProject(r); scoped {
		writeError(w, r, apicode.ProjectScope, "a project-scoped credential cannot list Legion admission blocks")
		return
	}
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
	projects = slices.DeleteFunc(projects, func(block legion.AdmissionBlock) bool {
		return !viewerSeesProject(viewer, block.Project)
	})
	WriteJSON(w, http.StatusOK, legionAdmissionBlocksResponse{Projects: projects})
}
