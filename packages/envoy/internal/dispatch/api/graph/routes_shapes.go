// routes_shapes.go declares the query parameters of this package's routes.
// How a route states its shape is in core's routes_shapes.go.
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
