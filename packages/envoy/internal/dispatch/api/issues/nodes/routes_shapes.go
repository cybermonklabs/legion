// routes_shapes.go declares the query parameters of this package's routes.
// How a route states its shape is in core's routes_shapes.go.
package nodes

type issueReferencesQuery struct {
	Versions  string `query:"versions"`
	Counts    string `query:"counts" enum:"only"`
	Direction string `query:"direction" enum:"out,in"`
	Limit     int    `query:"limit"`
	Offset    int    `query:"offset"`
}
