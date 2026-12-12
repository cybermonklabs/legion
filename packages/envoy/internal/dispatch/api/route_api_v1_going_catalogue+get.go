package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodGet,
	Pattern: goingCataloguePath,
	Auth:    authAny,
	Description: goingCatalogueDescription +
		" The catalogue uses Dispatch tool specs from packages/contracts/src/dispatch-tools.ts. The response " +
		"lists the actions and returns their count as total, as does v2. An entry gives action, such as " +
		"dispatch_issue, and the complete description from the tool spec. routes lists the method and pattern " +
		"of each write. relations names structural edge kinds or block[] attributes. request gives the tool's " +
		"argument schema. How a model's choice among the actions holds up as the list grows is unmeasured. The " +
		"server refuses to mount an invalid catalogue. This includes an unknown route, a route not classed as " +
		"a write, an unbound path placeholder, or a relation outside both edge families.",
	Handler:   (*server).getGoingCatalogue,
	Successor: successorIs(http.MethodGet, "/going-actions"),
	Read:      readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape:     routeShape{Status: http.StatusOK, Response: goingCatalogueBody{}},
})
