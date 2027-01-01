// routes_shapes.go holds what a route's shape is written in: routeShape, the answers it names,
// the query-parameter structs, and the check that every route states one. Each route states its
// own shape in its own file (routeDecl.Shape): what it takes, what it answers, and with which
// status. Paths, auth and prose alone would describe no body, so the shapes are the data the
// OpenAPI documents are reflected out of (INFRA-1406), and a routeRow carries the same in its own
// Query, Body and Shape columns (routes_versions.go). Nothing here changes behaviour: no handler
// reads a type declared below, and the query structs are declarations alone -
// `r.URL.Query().Get` and `.Has` differ on an absent key, so moving forty handlers' reads onto a
// struct would be a behaviour change, and is not this file's business.
package graph

type referenceTargetsQuery struct {
	Ref []string `query:"ref"`
}

type referencesQuery struct {
	To             string `query:"to"`
	From           string `query:"from"`
	Kind           string `query:"kind"`
	DependencyKind string `query:"dependency_kind" enum:"build,runtime"`
	Since          int64  `query:"since"`
	View           string `query:"view" enum:"node"`
}

type referenceQuestionsQuery struct {
	Kind string `query:"kind" enum:"artifact,ask,comment,message"`
	ID   string `query:"id"`
}

type blockLinksQuery struct {
	From string `query:"from"`
	To   string `query:"to"`
}

type nearCopyChecksQuery struct {
	Project string `query:"project"`
	From    string `query:"from"`
	To      string `query:"to"`
	After   string `query:"after"`
	Limit   int    `query:"limit"`
}
