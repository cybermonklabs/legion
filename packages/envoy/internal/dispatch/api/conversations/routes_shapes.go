// routes_shapes.go declares the query parameters of this package's routes.
// How a route states its shape is in core's routes_shapes.go.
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
