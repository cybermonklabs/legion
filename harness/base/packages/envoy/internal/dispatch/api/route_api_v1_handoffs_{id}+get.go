package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/handoffs/{id}",
	Caller:      callerRule{Kind: callerSignedIn},
	Sight:       sightUntilPrivate,
	Description: "One handoff by id with its body, the text as stored, check_states_serial only where a handoff another release wrote stores one: this build stores none, so the member is absent from every handoff it writes, and step_session where the handoff stores one (a handoff the issue's own Legion daemon wrote for a step, naming the step's session); 404 HANDOFF_NOT_FOUND when there is none, 400 HANDOFF_ID_INPUT for an id that is not a uuid.",
	Handler:     (*server).getHandoff,
	Successor:   successorIs(http.MethodGet, "/handoffs/{id}"),
	ID:          &idRoute{Reason: "a handoff id: one phase's record on an issue"},
	Read:        readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape:       routeShape{Status: http.StatusOK, Response: handoffRead{}},
})
