// routes_shapes.go declares the query parameters of this package's routes.
// How a route states its shape is in core's routes_shapes.go.
package lists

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
