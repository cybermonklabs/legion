package api

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodPost,
	Pattern: "/api/v1/issues/{key}/handoffs/{phase}",
	Auth:    authBearer,
	Description: fmt.Sprintf("Record a session's handoff for one phase of an issue {actor, body}: the session names itself in actor (400 ACTOR_KIND otherwise; a cookie caller is 403 HANDOFF_FORBIDDEN), and the issue's Legion daemon, on its own broker token holding legion-status, names the session of the step it writes the handoff for, which is the record's author (any other caller whose credential proves a session and names another is 403 ACTOR_SESSION_MISMATCH), phase is a lowercase slug (%s, 400 HANDOFF_INPUT otherwise), and body is one JSON object as a string (400 HANDOFF_INPUT otherwise) of at most %d bytes (413 CAP_EXCEEDED), stored as sent with each CR LF and lone CR of its whitespace written as a line feed. The record is the phase's next version, from 1; a closed issue is 409 ISSUE_CLOSED. Answers 201 {id, issue_key, phase, version, author, created_at} and appends handoff.recorded {handoff_id, phase, version}, which never carries the body."+
		"\n\n"+
		"Dispatch assigns the phase's next version under the issue owner lock. It appends handoff.recorded in "+
		"the same transaction as the handoff. The event has no body and notifies no one. An over-cap response "+
		"names the body limit.\n\n"+
		"A retry of the same request with the same Idempotency-Key replays the original 201 and does not "+
		"record another version.",
		contracts.HandoffPhasePattern, contracts.DispatchHandoffBodyMax,
	),
	Handler:    (*server).createHandoff,
	Successor:  successorIs(http.MethodPost, "/issues/{key}/handoffs"),
	WriteClass: scopeProject,
	Shape: routeShape{
		Status: http.StatusCreated, Response: model.HandoffSummary{}, Request: createHandoffInput{},
	},
})
