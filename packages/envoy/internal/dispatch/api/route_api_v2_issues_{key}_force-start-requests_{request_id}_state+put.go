package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPut, Pattern: "/issues/{key}/force-start-requests/{request_id}/state", Auth: authAny, Versions: onlyV2,
		Sight: sightPath,
		Description: "Publish the daemon's committed Force start decision, with a body selected by state: started or refused. " +
			"Requires the broker-proven legion-daemon:<PROJECT> session for this issue's own project, callerProject equal to that project, " +
			"and legion-status, regardless of compatibility settings. Refused requires a prerequisite code and message. " +
			"The same decision returns unchanged, and a different decision is 409 FORCE_START_DECISION_CONFLICT. " +
			"Delayed publication is accepted after the request deadline. A new decision and issue.force_start_decided commit together. " +
			"Publication occurs only after commit. Pending is not a daemon decision and is 400 STATE_INVALID.",
		Handler:  s.putForceStartDecision,
		Resource: "state", Kind: kindState,
		Body: requestBody{Kind: bodyStateUnion, Arms: map[string]any{
			"started": forceStartStartedInput{},
			"refused": forceStartRefusedInput{},
		}},
		Shape: routeShape{Status: http.StatusOK, Response: model.ForceStartResult{}},
		Scope: scopeProject, ProjectOf: projectPathIssue,
		Replay:              replayRecovered(s, s.replayForceStartDecision),
		ForceStartPublisher: true,
		Refusals: []apicode.Refusal{
			undeclaredKeyRefusal, issueMissingRefusal, actingSessionMismatchRefusal,
			{Condition: apicode.RoleHolderNotTheDaemon, Code: apicode.RoleHolderForbidden},
			{Condition: apicode.ForceStartRequestMissing, Code: apicode.ForceStartRequestNotFound},
			{Condition: apicode.ForceStartDecisionInvalid, Code: apicode.ForceStartDecisionInput},
			{Condition: apicode.ForceStartDecisionReplaced, Code: apicode.ForceStartDecisionConflict},
		},
	}
})
