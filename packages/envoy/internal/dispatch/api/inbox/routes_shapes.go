// routes_shapes.go holds what a route's shape is written in: routeShape, the answers it names,
// the query-parameter structs, and the check that every route states one. Each route states its
// own shape in its own file (routeDecl.Shape): what it takes, what it answers, and with which
// status. Paths, auth and prose alone would describe no body, so the shapes are the data the
// OpenAPI documents are reflected out of (INFRA-1406), and a routeRow carries the same in its own
// Query, Body and Shape columns (routes_versions.go). Nothing here changes behaviour: no handler
// reads a type declared below, and the query structs are declarations alone -
// `r.URL.Query().Get` and `.Has` differ on an absent key, so moving forty handlers' reads onto a
// struct would be a behaviour change, and is not this file's business.
package inbox

type inboxQuery struct {
	Project               []string `query:"project"`
	Assignee              string   `query:"assignee"`
	AsOf                  string   `query:"as_of"`
	ExcludeProject        []string `query:"exclude_project"`
	Kind                  string   `query:"kind" enum:"approval,ask"`
	WaitingOn             string   `query:"waiting_on" enum:"human,agent"`
	ExcludeQuestionPrefix string   `query:"exclude_question_prefix"`
	View                  string   `query:"view" enum:"keys"`
	ConfirmEmpty          bool     `query:"confirm_empty"`
}
