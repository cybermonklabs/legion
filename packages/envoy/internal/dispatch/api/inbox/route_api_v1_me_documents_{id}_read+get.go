package inbox

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/me/documents/{id}/read",
	Caller:      core.CallerRule{Kind: core.CallerPersonForAPI},
	Sight:       core.SightPathForAPI,
	ProjectOf:   core.ProjectPathArtifactForAPI,
	Description: "The caller's last read version of a document {artifact_id, version, read_at}; version and read_at are null when they have read none.",
	Handler: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: apiMoveServer}).getDocumentRead(arg0, arg1)
	},
	Successor: core.SuccessorIs(http.MethodGet, "/me/marks/{kind}/{id}", "kind=document"),
	ID:        &core.IdRoute{Kind: "artifact", NotFound: apicode.ArtifactNotFound},
	Read:      core.ReadEntry{Writes: core.ReadWritesNothingForAPI, AsOf: core.AsOfNoHistoryForAPI},
	Shape:     core.RouteShape{Status: http.StatusOK, Response: model.DocumentRead{}},
})
