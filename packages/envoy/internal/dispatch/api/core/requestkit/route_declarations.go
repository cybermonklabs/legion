package requestkit

// RouteDeclaration is one route /api/v2 serves, with four declarations of its row that GET /api/v2
// does not carry.
type RouteDeclaration struct {
	Method              string `json:"method"`
	Path                string `json:"path"`
	NoRequestKey        bool   `json:"no_request_key"`
	CallerIntrospection bool   `json:"caller_introspection"`
	AnswersAsOf         bool   `json:"answers_as_of"`
	ReleasesRefusals    bool   `json:"releases_refusals"`
}
