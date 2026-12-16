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
	Description: fmt.Sprintf("Record a session's handoff for one phase of an issue {actor, body, step_session}: the session names itself in actor (400 ACTOR_KIND otherwise; a cookie caller is 403 HANDOFF_FORBIDDEN; an actor naming another writer is 403 ACTOR_SESSION_MISMATCH), step_session names the session of the step the handoff reports, which only the Legion daemon of the issue's own project writes, on its own broker token holding legion-status, writing the handoff as itself (403 HANDOFF_FORBIDDEN for any other caller, 400 HANDOFF_INPUT for blank text), phase is a lowercase slug (%s, 400 HANDOFF_INPUT otherwise), and body is one JSON object as a string (400 HANDOFF_INPUT otherwise) of at most %d bytes (413 CAP_EXCEEDED), stored as sent with each CR LF and lone CR of its whitespace written as a line feed. The record is the phase's next version, from 1; a closed issue is 409 ISSUE_CLOSED. A test handoff first waits until each check states mark of its issue that was due when the handoff began is settled, so each check.state_changed event its results caused is published, and stores the issue's check states serial then, check_states_serial, the serial of the issue's newest state event before handoff.recorded (0 for none); past %s it is 503 CHECK_STATES_UNSETTLED and records nothing, an answer an Idempotency-Key keeps, so the handoff is written again under a new key. Another phase waits for nothing and stores no serial. Answers 201 {id, issue_key, phase, version, author, created_at, check_states_serial?, step_session?} and appends handoff.recorded {handoff_id, phase, version}, which never carries the body."+
		"\n\n"+
		"Dispatch assigns the phase's next version under the issue owner lock. It appends handoff.recorded in "+
		"the same transaction as the handoff. The event has no body and notifies no one. An over-cap response "+
		"names the body limit.\n\n"+
		"The test handoff waits before opening its transaction. It waits only for marks one read finds "+
		"committed and due by the database's clock when the wait begins; a mark committed after that read "+
		"or due later, such as a CI-record read retry or an expiry mark, is not waited for. The deadline "+
		"starts before that first read and bounds every read. The handoff then reads its check states "+
		"serial under the issue owner lock, which the settler also takes before advancing the serial, "+
		"so no state event commits between that serial read and handoff.recorded. A handoff written by "+
		"the previous release has no serial. POST /api/v2/issues/{key}/handoffs with phase test waits, "+
		"stores and answers the same serial; the handoff summary and detail reads include a stored "+
		"check_states_serial.\n\n"+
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
