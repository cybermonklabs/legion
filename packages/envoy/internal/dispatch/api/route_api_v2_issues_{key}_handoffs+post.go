package api

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/issues/{key}/handoffs", Auth: authBearer, Versions: onlyV2,
		Description: fmt.Sprintf("Record a session's handoff for one phase of an issue, under a "+
			"bearer credential (a cookie caller is 403 HANDOFF_FORBIDDEN): the session names itself in actor where its "+
			"credential proves none (400 ACTOR_KIND otherwise), and a credential that proves a session may leave actor "+
			"out, an actor naming another writer then being 403 ACTOR_SESSION_MISMATCH; step_session names the "+
			"session of the step the handoff reports, which only the Legion daemon of the issue's own project "+
			"writes, on its own broker token holding legion-status, writing the handoff as itself (403 "+
			"HANDOFF_FORBIDDEN for any other caller, 400 HANDOFF_INPUT for blank text), and which a read answers "+
			"where the record holds one; phase is a lowercase slug (%s), "+
			"and body is one JSON object as a string of at most "+
			"%d bytes (413 REQUEST_TOO_LARGE), stored as sent with each CR LF and lone CR of its whitespace written as "+
			"a line feed; a phase string that is not such a slug, a body "+
			"string that is not one JSON object, or no body, is 400 HANDOFF_INPUT, and a phase or a body that is "+
			"neither a JSON string nor null 400 INVALID_JSON. The record is the phase's next version, from 1; a "+
			"closed issue is 409 ISSUE_CLOSED. No phase waits for the check states its issue's results changed, as "+
			"POST /api/v1/issues/{key}/handoffs/{phase} does not, and this build never answers 503 "+
			"CHECK_STATES_UNSETTLED, the refusal of a release whose test handoff waits for them. No handoff stores "+
			"or answers check_states_serial: Dispatch stores each check state and appends no check.state_changed "+
			"for a serial to count. Answers 201 "+
			"and appends handoff.recorded, "+
			"which never carries the body. The phase's next version is assigned under the issue-owner lock. "+
			"The handoff and one handoff.recorded event commit in the same transaction. "+
			"The quiet event carries {handoff_id, phase, version} and notifies nobody. An over-limit refusal names the body limit. "+
			"Repeating the request with the same Idempotency-Key replays its original 201 without creating another version. "+
			"404 ISSUE_NOT_FOUND.", contracts.HandoffPhasePattern, contracts.DispatchHandoffBodyMax),
		Handler:  s.createIssueHandoffV2,
		Resource: "handoffs", Kind: kindCollection, Key: "{id}",
		Body:  requestBody{Kind: bodyJSON, Type: createHandoffV2Input{}},
		Shape: routeShape{Status: http.StatusCreated, Response: model.HandoffSummary{}},
		Scope: scopeProject, ProjectOf: projectPathIssue,
		BodyLimit: handoffBodyLimit,
		Refusals: []apicode.Refusal{
			undeclaredKeyRefusal, issueMissingRefusal, issueClosedRefusal, handoffInputRefusal,
			{Condition: apicode.HandoffFromCookie, Code: apicode.HandoffForbidden},
		},
	}
})
