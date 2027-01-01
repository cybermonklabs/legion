// routes_shapes.go declares the query parameters of this package's routes.
// How a route states its shape is in core's routes_shapes.go.
package inbox

type inboxQuery struct {
	Project  string `query:"project"`
	Assignee string `query:"assignee"`
	AsOf     string `query:"as_of"`
}
