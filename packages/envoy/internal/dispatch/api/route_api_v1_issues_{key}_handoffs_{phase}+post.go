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
	Description: fmt.Sprintf("Record a session's handoff for one phase of an issue {actor, body}: the session names itself in actor (400 ACTOR_KIND otherwise; a cookie caller is 403 HANDOFF_FORBIDDEN), phase is a lowercase slug (%s, 400 HANDOFF_INPUT otherwise), and body is one JSON object as a string (400 HANDOFF_INPUT otherwise) of at most %d bytes (413 CAP_EXCEEDED), stored as sent with each CR LF and lone CR of its whitespace written as a line feed. The record is the phase's next version, from 1; a closed issue is 409 ISSUE_CLOSED. A test handoff first waits until each check states mark of its issue that was due when the handoff began is settled, so each check state its results changed is stored; past %s it is 503 CHECK_STATES_UNSETTLED and records nothing, an answer an Idempotency-Key keeps, so the handoff is written again under a new key. No handoff stores a check states serial: Dispatch stores each check state and appends no check.state_changed for a serial to count, so check_states_serial stays unset. Answers 201 {id, issue_key, phase, version, author, created_at} and appends handoff.recorded {handoff_id, phase, version}, which never carries the body."+
		"\n\n"+
		"Dispatch assigns the phase's next version under the issue owner lock. It appends handoff.recorded in "+
		"the same transaction as the handoff. The event has no body and notifies no one. An over-cap response "+
		"names the body limit.\n\n"+
		"The test handoff waits before opening its transaction. It waits only for marks one read finds "+
		"committed and due by the database's clock when the wait begins; a mark committed after that read "+
		"or due later, such as a CI-record read retry or an expiry mark, is not waited for. The deadline "+
		"starts before that first read and bounds every read. The handoff's transaction then takes the "+
		"issue owner lock, which the settler also takes. A handoff written by the previous release has "+
		"no serial either. POST /api/v2/issues/{key}/handoffs with phase test waits the same way and "+
		"stores no serial; the handoff summary and detail reads include check_states_serial only where "+
		"a handoff an earlier release wrote stores one.\n\n"+
		"A retry of the same request with the same Idempotency-Key replays the original 201 and does not "+
		"record another version.",
		contracts.HandoffPhasePattern, contracts.DispatchHandoffBodyMax, checkStatesProduction.fenceWait,
	),
	Handler:    (*server).createHandoff,
	Successor:  successorIs(http.MethodPost, "/issues/{key}/handoffs"),
	WriteClass: scopeProject,
	Shape: routeShape{
		Status: http.StatusCreated, Response: model.HandoffSummary{}, Request: createHandoffInput{},
	},
})
