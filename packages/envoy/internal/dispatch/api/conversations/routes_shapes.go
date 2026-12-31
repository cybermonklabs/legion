// routes_shapes.go holds what a route's shape is written in: routeShape, the answers it names,
// the query-parameter structs, and the check that every route states one. Each route states its
// own shape in its own file (routeDecl.Shape): what it takes, what it answers, and with which
// status. Paths, auth and prose alone would describe no body, so the shapes are the data the
// OpenAPI documents are reflected out of (INFRA-1406), and a routeRow carries the same in its own
// Query, Body and Shape columns (routes_versions.go). Nothing here changes behaviour: no handler
// reads a type declared below, and the query structs are declarations alone -
// `r.URL.Query().Get` and `.Has` differ on an absent key, so moving forty handlers' reads onto a
// struct would be a behaviour change, and is not this file's business.
package conversations

type messageReplyQuery struct {
	FollowUp bool `query:"follow_up"`
}

type postHistoryQuery struct {
	Before string `query:"before"`
	AsOf   string `query:"as_of"`
}

type issueCommentsQuery struct {
	Artifact string `query:"artifact"`
	Order    string `query:"order" enum:"activity"`
	Limit    int    `query:"limit"`
	Before   string `query:"before"`
	Author   string `query:"author"`
	Person   string `query:"person" enum:"in,none"`
	// AsOf is the cut the route answers as of (asOfQuery). With Order it is 400
	// AS_OF_NOT_SERVED: a page of threads is answered at the present only (refuseThreadPageAtCut).
	AsOf string `query:"as_of"`
}

type issueMessagesQuery struct {
	Order  string `query:"order" enum:"activity"`
	Limit  int    `query:"limit"`
	Before string `query:"before"`
	Author string `query:"author"`
	Person string `query:"person" enum:"in,none"`
	// AS_OF_NOT_SERVED: a page of threads is answered at the present only (refuseThreadPageAtCut).
	AsOf string `query:"as_of"`
}
