package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/issues/{key}/handoffs/{phase}/latest",
	Caller:      callerRule{Kind: callerSignedIn},
	Sight:       sightPath,
	Description: "The newest handoff of one phase of an issue with its body, the text as stored, check_states_serial only where a handoff another release wrote stores one: this build stores none, so the member is absent from every handoff it writes, and step_session where the handoff stores one (a handoff the issue's own Legion daemon wrote for a step, naming the step's session); 404 HANDOFF_NOT_FOUND when the phase has none. A closed issue's read too.",
	Handler:     (*server).getLatestHandoff,
	Successor:   deletedFor(http.MethodGet, "/issues/{key}/handoffs?phase={phase}&sort=-version&limit=1&include=body"),
	Read:        readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	// The two reads of one handoff with its body answer handoffRead, whose field_trees carries
	// the tree of each text the body's card draws.
	Shape: routeShape{Status: http.StatusOK, Response: handoffRead{}},
})
