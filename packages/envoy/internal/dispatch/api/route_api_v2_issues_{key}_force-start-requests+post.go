package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/issues/{key}/force-start-requests", Auth: authAny, Versions: onlyV2,
		Sight: sightPath,
		Description: "Create a Force start request using the force-start scope alone. Dispatch records authorization and an issue.force_start_requested event together. " +
			"Only the configured project daemon decides whether the run may start. No configured daemon is 404 LEGION_NOT_CONFIGURED and creates no request. " +
			"A cookie records its person, a personal token its owner and token attribution, and a broker token its owner and proven session. " +
			"A session named only by the request remains unproven. The request expires at its stored deadline. " +
			"Waits up to the shared request window for a stored decision. Answers 201 with request_id, issue and state: started, refused or pending. " +
			"A known generation is included. Refused includes a prerequisite code and message. Pending reports no outcome and retains request_id for recovery. " +
			"A repeat under the same Idempotency-Key recovers the same request and its current state, even after a stored pending answer or a lost first answer.",
		Handler:  s.createForceStart,
		Resource: "force-start-requests", Kind: kindCollection, Key: "{request_id}",
		Body:        requestBody{Kind: bodyJSON, Type: forceStartInput{}, Optional: true},
		Shape:       routeShape{Status: http.StatusCreated, Response: model.ForceStartResponse{}},
		OAuthScopes: routeScopeSet{model.ScopeForceStart},
		Scope:       scopeProject, ProjectOf: projectPathIssue,
		Replay: replayRecovered(s, s.replayForceStart),
		Refusals: []apicode.Refusal{
			undeclaredKeyRefusal, issueMissingRefusal, actingSessionMismatchRefusal,
			{Condition: apicode.ForceStartDaemonUnconfigured, Code: apicode.LegionNotConfigured},
		},
	}
})
