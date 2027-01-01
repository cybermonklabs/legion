// routes_shapes.go holds the check that every route states a shape.
// How a route states its shape is in core's routes_shapes.go.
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
