package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodPost,
	Pattern:     "/api/v1/issues/{key}/asks",
	Auth:        authAny,
	Description: "Open a question ask on an issue (options optional). Before an agent session's ask is written, a repeat check searches answered question asks (of the project, the issue and its parent) and recorded decisions, refusing a likely repeat with 409 POSSIBLE_REPEAT and its candidates unless force is true; a check that does not answer in time lets the ask in. After the write commits, a related-item check searches the project for the question and waits at most 5 seconds; the response's advice.suggestions says whether it found related items (outcome, with the reason in missing when not made), how it searched, and the three items most like it with each ask item's answer state.",
	Handler:     (*server).createAsk,
	Successor:   successorIs(http.MethodPost, "/issues/{key}/asks"),
	WriteClass:  scopeProject,
	Shape: routeShape{
		Status: http.StatusCreated, Response: shapedAsk{}, Request: createAskInput{}, Advice: writeAdvice{},
		Refusals: []routeAnswer{{Status: http.StatusConflict, Body: askRepeatError{}}},
	},
})
