package documents

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/schema/blocks",
	Caller:      routing.Caller{Kind: routing.CallerNone},
	Sight:       routing.SightDeployment,
	Description: "The typed document block schema this process installed, as JSON {version, nodes, marks, types}, and beside it, read from the store on each request: store_types, every type of the store that declares no block type, by name, with the attributes its attribute nodes hold; and lens_kinds, the lens catalogue by id, each kind with its address, its words and in sources the constraint holding its primary source (standard) and that source's reference. A caller that sent Dispatch-Trees: 1 is also given words_tree on each kind and standard_tree and reference_tree on each source: each text as the tree a reader is shown. A type or a lens kind written after the process started is answered by its next request, and neither moves the version.",
	Handler: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: apiMoveServer}).getBlockSchema(arg0, arg1)
	},
	Successor: core.SuccessorIs(http.MethodGet, "/block-schema"),
	Read:      routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
	Shape:     core.RouteShape{Status: http.StatusOK, Response: blockSchemaRead{}},
})
