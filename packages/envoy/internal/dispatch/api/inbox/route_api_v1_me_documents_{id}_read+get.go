package inbox

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/me/documents/{id}/read",
	Caller:      routing.Caller{Kind: routing.CallerPerson},
	Sight:       routing.SightPath,
	ProjectOf:   routing.ProjectPathArtifact,
	Description: "The caller's last read version of a document {artifact_id, version, read_at}; version and read_at are null when they have read none.",
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).getDocumentRead(arg0, arg1)
	},
	Successor: core.SuccessorIs(http.MethodGet, "/me/marks/{kind}/{id}", "kind=document"),
	ID:        &routing.IDRoute{Kind: "artifact", NotFound: apicode.ArtifactNotFound},
	Read:      routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
	Shape:     core.RouteShape{Status: http.StatusOK, Response: model.DocumentRead{}},
})
