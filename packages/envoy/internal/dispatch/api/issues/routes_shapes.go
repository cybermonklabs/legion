// routes_shapes.go declares the query parameters of this package's routes.
// How a route states its shape is in core's routes_shapes.go.
package issues

type issueReadQuery struct {
	AsOf              string `query:"as_of"`
	ReferencedByCount string `query:"referenced_by_count" enum:"none"`
	Artifacts         string `query:"artifacts" enum:"documents"`
	Versions          string `query:"versions" enum:"latest"`
}

type issueResultsQuery struct {
	At          string `query:"at"`
	AsOf        string `query:"as_of"`
	Results     string `query:"results" enum:"standing"`
	Check       string `query:"check"`
	Comparisons string `query:"comparisons" enum:"none"`
	Exclude     string `query:"exclude" enum:"results"`
}

type issueResolveQuery struct {
	Ref  string `query:"ref"`
	AsOf string `query:"as_of"`
}

type issueReferencesQuery struct {
	Versions  string `query:"versions"`
	Counts    string `query:"counts" enum:"only"`
	Direction string `query:"direction" enum:"out,in"`
	Limit     int    `query:"limit"`
	Offset    int    `query:"offset"`
}

type handoffBodiesQuery struct {
	IDs string `query:"ids"`
}
