package documents

import (
	"net/http"
	"strconv"

	"github.com/sjawhar/envoy/dispatchops/documents"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/artifacts/{id}/spec-form",
	Caller:  routing.Caller{Kind: routing.CallerSignedIn},
	Sight:   routing.SightPath,
	Description: "Read the form of The Spec in one version of a document, with no side effect: ?version=N, or the latest settled version. " + documents.SpecFormText +
		"The version parameter must be an integer from 1 to " + strconv.FormatInt(maxApprovalVersion, 10) +
		". An invalid version " +
		"parameter returns 400 INVALID_QUERY. Without a version parameter, a document with no settled version " +
		"returns 409 NO_VERSION.",
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).getArtifactSpecForm(arg0, arg1)
	},
	Successor: core.SuccessorIs(http.MethodGet, "/artifacts/{id}/spec-form"),
	ID:        &routing.IDRoute{Kind: "artifact", NotFound: apicode.ArtifactNotFound},
	Read:      routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
	Shape: core.RouteShape{
		Status: http.StatusOK, Response: displaymodel.SpecFormRead{}, Params: specFormQuery{},
	},
})
