// routes_shapes.go declares the query parameters of this package's routes.
// How a route states its shape is in core's routes_shapes.go.
package issues

type issueReadQuery struct {
	AsOf              string `query:"as_of"`
	ReferencedByCount string `query:"referenced_by_count" enum:"none"`
	Artifacts         string `query:"artifacts" enum:"documents"`
	Versions          string `query:"versions" enum:"latest"`
}

type issueResolveQuery struct {
	Ref  string `query:"ref"`
	AsOf string `query:"as_of"`
}

type handoffBodiesQuery struct {
	IDs string `query:"ids"`
}

type issueEventListQuery struct {
	After        int    `query:"after"`
	Before       int    `query:"before"`
	IDs          string `query:"ids"`
	Order        string `query:"order"`
	Limit        int    `query:"limit"`
	ExcludeTypes string `query:"exclude_types"`
	AsOf         string `query:"as_of"`
	Include      string `query:"include" enum:"criteria"`
}
