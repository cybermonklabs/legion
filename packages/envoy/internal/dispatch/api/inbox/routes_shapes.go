// routes_shapes.go declares the query parameters of this package's routes.
// How a route states its shape is in core's routes_shapes.go.
package inbox

type inboxQuery struct {
	Project               []string `query:"project"`
	Assignee              string   `query:"assignee"`
	AsOf                  string   `query:"as_of"`
	Kind                  string   `query:"kind" enum:"approval,ask"`
	WaitingOn             string   `query:"waiting_on" enum:"human,agent"`
	ExcludeProject        []string `query:"exclude_project"`
	ExcludeQuestionPrefix string   `query:"exclude_question_prefix"`
}
