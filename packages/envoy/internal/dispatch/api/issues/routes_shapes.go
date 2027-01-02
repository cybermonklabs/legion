// routes_shapes.go holds what a route's shape is written in: routeShape, the answers it names,
// the query-parameter structs, and the check that every route states one. Each route states its
// own shape in its own file (routeDecl.Shape): what it takes, what it answers, and with which
// status. Paths, auth and prose alone would describe no body, so the shapes are the data the
// OpenAPI documents are reflected out of (INFRA-1406), and a routeRow carries the same in its own
// Query, Body and Shape columns (routes_versions.go). Nothing here changes behaviour: no handler
// reads a type declared below, and the query structs are declarations alone -
// `r.URL.Query().Get` and `.Has` differ on an absent key, so moving forty handlers' reads onto a
// struct would be a behaviour change, and is not this file's business.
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

type issueListQuery struct {
	Order        string   `query:"order" enum:"status,rank"`
	Pinned       bool     `query:"pinned"`
	Project      []string `query:"project"`
	Status       []string `query:"status"`
	Parent       string   `query:"parent"`
	Label        []string `query:"label"`
	UpdatedSince string   `query:"updated_since"`
	ClosedSince  string   `query:"closed_since"`
	ClosedBefore string   `query:"closed_before"`
	Priority     []string `query:"priority"`
	Advances     []string `query:"advances"`
	Own          bool     `query:"own"`
	Moved        bool     `query:"moved"`
	RouteStatus  string   `query:"route_status"`
	Open         bool     `query:"open"`
	Limit        int      `query:"limit"`
	Offset       int      `query:"offset"`
	After        string   `query:"after"`
	AsOf         string   `query:"as_of"`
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
