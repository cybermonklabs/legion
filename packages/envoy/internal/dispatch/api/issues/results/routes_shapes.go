// routes_shapes.go declares the query parameters of this package's routes.
// How a route states its shape is in core's routes_shapes.go.
package results

type issueResultsQuery struct {
	At           string `query:"at"`
	AsOf         string `query:"as_of"`
	Results      string `query:"results" enum:"standing"`
	Check        string `query:"check"`
	Comparisons  string `query:"comparisons" enum:"none"`
	Exclude      string `query:"exclude" enum:"results"`
	Verification string `query:"verification" enum:"approved"`
}
