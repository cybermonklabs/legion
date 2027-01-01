// routes_shapes.go declares the query parameters of this package's routes.
// How a route states its shape is in core's routes_shapes.go.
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
