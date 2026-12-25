package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:       http.MethodPost,
	Pattern:      statementsHookPattern,
	Auth:         authAny,
	Sight:        sightDeployment,
	Description:  "Test hook: {method, path, frames} serves one GET request again, alone, through every layer the server serves it through and with the caller's own credentials, and answers the SQL it sent: {method, path, status, error_code, statements, relations, reasons}. method is GET, and path a path on this server with its query. GET /ws/live uses the mounted GET route's path matching, opens a live socket, sends frames, each an events subscribe frame's JSON text with a distinct, nonempty sub identifier, and waits for each subscription's first answer. Malformed frame JSON, a type other than subscribe, other view kinds and missing or duplicate sub identifiers are 400 INVALID_BODY before a socket opens. statements holds the text of each statement, with no argument values, including the statements of work the request left running after its answer, and none of the server's own work. status and error_code are the replayed request's own answer. relations is every relation the statements read, write or lock, with their views, functions, triggers and foreign keys; a statement that cannot be resolved selects every table, and reasons says why. A method other than GET, a nonlocal path or this hook's own path is 400 INVALID_BODY. An Idempotency-Key keeps nothing. Not mounted otherwise.",
	Handler:      (*server).readRequestStatements,
	TestHook:     true,
	NoRequestKey: true,
	WriteClass:   scopeDeployment,
	Shape:        routeShape{Status: http.StatusOK, Response: statementsHookAnswer{}, Request: statementsHookInput{}},
})
