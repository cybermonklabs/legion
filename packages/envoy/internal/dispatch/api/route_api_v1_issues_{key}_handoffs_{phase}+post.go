package api

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var routePostV1IssuesKeyHandoffsPhase = declareRoute(routeDecl{
	Method:  http.MethodPost,
	Pattern: "/api/v1/issues/{key}/handoffs/{phase}",
	Caller:  callerRule{Kind: callerBearer, Refusal: apicode.HandoffForbidden},
	Sight:   sightPath,
	Description: fmt.Sprintf("Record a session's handoff for one phase of an issue {actor, body, step_session}: the session names itself in actor (400 ACTOR_KIND otherwise; a cookie caller is 403 HANDOFF_FORBIDDEN; an actor naming another writer is 403 ACTOR_SESSION_MISMATCH), step_session names the session of the step the handoff reports, which only the Legion daemon of the issue's own project writes, on its own broker token holding legion-status, writing the handoff as itself (403 HANDOFF_FORBIDDEN for any other caller, 400 HANDOFF_INPUT for blank text), phase is a lowercase slug (%s, 400 HANDOFF_INPUT otherwise), and body is one JSON object as a string (400 HANDOFF_INPUT otherwise) of at most %d bytes (413 CAP_EXCEEDED), stored as sent with each CR LF and lone CR of its whitespace written as a line feed. The record is the phase's next version, from 1; a closed issue is 409 ISSUE_CLOSED. No phase waits for the check states its issue's results changed, and this build never answers 503 CHECK_STATES_UNSETTLED, the refusal of a release whose test handoff waits for them. No handoff stores a check states serial, so check_states_serial stays unset. Answers 201 {id, issue_key, phase, version, author, created_at, step_session?} and appends handoff.recorded {handoff_id, phase, version, waits_for?}, which never carries the body."+
		"\n\n"+
		"An ask block in a field rendered as Markdown is refused with 400 DECISION_BLOCK_IN_BODY. "+
		"Put examples in a fenced code block.\n\n"+
		"Dispatch assigns the phase's next version under the issue owner lock. It appends handoff.recorded in "+
		"the same transaction as the handoff. The event has no body, only the body's waits_for where that is a "+
		"non-empty list of texts, and notifies no one. An over-cap response names the body limit.\n\n"+
		"A handoff written by the previous release has no serial. POST /api/v2/issues/{key}/handoffs "+
		"with phase test waits for nothing and stores no serial either; the handoff summary and detail reads "+
		"include check_states_serial only where a handoff another release wrote stores one.\n\n"+
		"A retry of the same request with the same Idempotency-Key replays the original 201 and does not "+
		"record another version.",
		contracts.HandoffPhasePattern, contracts.DispatchHandoffBodyMax,
	),
	Handler:    (*server).createHandoff,
	BodyLimit:  handoffBodyLimit,
	Successor:  successorIs(http.MethodPost, "/issues/{key}/handoffs"),
	WriteClass: scopeProject,
	Shape: routeShape{
		Status: http.StatusCreated, Response: model.HandoffSummary{}, Request: createHandoffInput{},
	},
})
