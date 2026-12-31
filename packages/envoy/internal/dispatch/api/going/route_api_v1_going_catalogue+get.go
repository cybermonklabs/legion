package going

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/going/catalogue",
	Caller:  routing.Caller{Kind: routing.CallerSignedIn},
	Sight:   routing.SightDeployment,
	Description: goingCatalogueDescription() +
		" The catalogue uses Dispatch tool specs from packages/contracts/src/dispatch-tools.ts. The response " +
		"lists the actions and returns their count as total, as does v2. The description lists excluded tools " +
		"and why, from goingToolsLeftOut. An entry gives action, such as dispatch_issue, and the complete " +
		"description from the tool spec. routes lists the method and pattern of each write. relations names " +
		"structural edge kinds or block[] attributes. request gives the tool's argument schema. example gives " +
		"a call that the schema accepts. How a model's choice among the actions holds up as the list grows " +
		"is unmeasured. The route takes no query and does not page the actions. The server refuses to mount an invalid " +
		"catalogue. This includes an unknown route, a route not classed as a write, an unbound path " +
		"placeholder, or a relation outside both edge families. The catalogue test reports writes that no " +
		"action performs. Such writes do not stop the server from mounting the catalogue. The excluded tools' " +
		"writes, dispatch_api aside, and the document header's review route are intentionally absent.",
	Handler: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: apiMoveServer}).getGoingCatalogue(arg0, arg1)
	},
	Successor: core.SuccessorIs(http.MethodGet, "/going-actions"),
	Read:      routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
	Shape:     core.RouteShape{Status: http.StatusOK, Response: goingCatalogueBody{}},
})
