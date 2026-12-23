package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	var refusalBody errorBody
	return routeRow{
		Method: http.MethodPost, Pattern: "/projects/{key}/legion-outages", Auth: authAny, Versions: onlyV2,
		Sight:    sightPath,
		Resource: "legion-outages", Kind: kindComputation,
		Description: "Join or end the project's Legion outage. Only its own proven daemon may call this route. The server chooses the outage's assignee and issue; each effect is idempotent. A join while another item's outage is open, and an end of an item whose join has not opened its issue, are 503 OUTAGE_NOT_READY and write nothing: each lands when the same write is sent again, under its own key, once the other has." + issueCloseChecksText,
		Handler:     s.postLegionOutage,
		Body:        requestBody{Kind: bodyJSON, Type: legionOutageInput{}},
		Shape: routeShape{
			Status: http.StatusOK, Response: legionOutageRecord{},
			Refusals: []routeAnswer{
				{Status: http.StatusConflict, Body: refusalBody},
				{Status: http.StatusServiceUnavailable, Body: refusalBody},
			},
		},
		Scope: scopeProject, ProjectOf: projectPathProject, ProjectScopedCallers: true,
		Replay:    replayKeptOrRecovered(s, s.replayOutage),
		NoCommand: "The Legion daemon writes this operation from its durable outbox.",
		Refusals: []apicode.Refusal{
			undeclaredKeyRefusal, projectMissingRefusal, projectInputRefusal,
			{Condition: apicode.RoleHolderNotTheDaemon, Code: apicode.RoleHolderForbidden},
			{Condition: apicode.OutageNotYet, Code: apicode.OutageNotReady},
			{Condition: apicode.IssueChecksUnpassed, Code: apicode.IssueChecksNotPassing},
			{Condition: apicode.IssueChecksUnread, Code: apicode.IssueChecksUnreadable},
			{Condition: apicode.IssueCloseChecksChanged, Code: apicode.IssueChecksChanged},
			{Condition: apicode.IssueCloseBasisMoves, Code: apicode.IssueCloseBasisChanged},
		},
	}
})
