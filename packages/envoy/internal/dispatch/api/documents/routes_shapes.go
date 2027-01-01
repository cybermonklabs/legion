// routes_shapes.go holds what a route's shape is written in: routeShape, the answers it names,
// the query-parameter structs, and the check that every route states one. Each route states its
// own shape in its own file (routeDecl.Shape): what it takes, what it answers, and with which
// status. Paths, auth and prose alone would describe no body, so the shapes are the data the
// OpenAPI documents are reflected out of (INFRA-1406), and a routeRow carries the same in its own
// Query, Body and Shape columns (routes_versions.go). Nothing here changes behaviour: no handler
// reads a type declared below, and the query structs are declarations alone -
// `r.URL.Query().Get` and `.Has` differ on an absent key, so moving forty handlers' reads onto a
// struct would be a behaviour change, and is not this file's business.
package documents

type issueArtifactsQuery struct {
	IncludeDeleted bool   `query:"include_deleted"`
	AsOf           string `query:"as_of"`
	Versions       string `query:"versions" enum:"latest"`
}

type ArtifactAsksQuery struct {
	State string `query:"state"`
	AsOf  string `query:"as_of"`
}

type artifactTextAsOfQuery struct {
	Blocks bool   `query:"blocks"`
	AsOf   string `query:"as_of"`
}

type artifactChangesQuery struct {
	From int `query:"from"`
	To   int `query:"to"`
}

type artifactVersionAsOfQuery struct {
	Download       bool   `query:"download"`
	Blocks         bool   `query:"blocks"`
	TaskIdentities bool   `query:"task-identities"`
	AsOf           string `query:"as_of"`
}

type ArtifactTextQuery struct {
	Blocks bool `query:"blocks"`
}

type ArtifactVersionQuery struct {
	Download       bool `query:"download"`
	Blocks         bool `query:"blocks"`
	TaskIdentities bool `query:"task-identities"`
}
