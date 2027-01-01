// routes_shapes.go holds what a route's shape is written in: routeShape, the answers it names,
// the query-parameter structs, and the check that every route states one. Each route states its
// own shape in its own file (routeDecl.Shape): what it takes, what it answers, and with which
// status. Paths, auth and prose alone would describe no body, so the shapes are the data the
// OpenAPI documents are reflected out of (INFRA-1406), and a routeRow carries the same in its own
// Query, Body and Shape columns (routes_versions.go). Nothing here changes behaviour: no handler
// reads a type declared below, and the query structs are declarations alone -
// `r.URL.Query().Get` and `.Has` differ on an absent key, so moving forty handlers' reads onto a
// struct would be a behaviour change, and is not this file's business.
package requestkit

import (
	"sort"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

func ShapelessRoutes(routes []core.ApiRoute) []string {
	var shapeless []string
	for _, route := range routes {
		name := route.Method + " " + route.Pattern
		shape := route.Shape
		switch {
		case !route.Columns:
			if !shape.Stated() {
				shapeless = append(shapeless, name+": no shape (its declaration's Shape)")
			}
		case shape.Status == 0:
			shapeless = append(shapeless, name+": no shape (its Shape column names no success status)")
		case shape.Params != nil || shape.Request != nil || shape.Multipart || shape.OptionalRequest || shape.OpaqueRequest != "":
			shapeless = append(shapeless, name+": its Shape column declares a request; a routeRow declares it in its Query and Body columns")
		}
	}
	sort.Strings(shapeless)
	return shapeless
}
