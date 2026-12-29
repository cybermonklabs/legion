package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/handoffs/{id}", Caller: callerRule{Kind: callerSignedIn}, Versions: onlyV2,
		Sight: sightUntilPrivate,
		Read:  s.declaredRead("GET /api/v1/handoffs/{id}"),
		Description: "One handoff by id with its body, the text as stored, check_states_serial only where a " +
			"handoff another release wrote stores one: this build stores none, so the member is absent from every handoff it writes, " +
			"and step_session where the handoff stores one (a handoff the issue's own Legion daemon wrote for a step, naming " +
			"the step's session); " +
			"a closed issue's too. A caller that sent Dispatch-Trees: 1 is also given field_trees: " +
			"the tree a reader is shown of each string the body's card draws, keyed by that string's JSON Pointer into " +
			"the body (/summary, /proof/0), as GET /api/v1/handoffs/{id} gives it. 404 HANDOFF_NOT_FOUND for an id no " +
			"handoff has.",
		Handler:  s.getHandoffV2,
		Resource: "handoffs", Kind: kindItem, Key: "{id}",
		Shape:       routeShape{Status: http.StatusOK, Response: handoffRead{}},
		IDs:         &idRoute{Reason: "a handoff id: one phase's record on an issue"},
		Refusals:    []apicode.Refusal{undeclaredKeyRefusal, handoffMissingRefusal},
		RefusalForm: RefusalProblem,
	}
})
