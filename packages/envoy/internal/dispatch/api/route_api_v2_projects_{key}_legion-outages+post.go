package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/projects/{key}/legion-outages", Caller: callerRule{Kind: callerProjectDaemon}, Versions: onlyV2,
		Sight:    sightPath,
		Resource: "legion-outages", Kind: kindComputation,
		Description: "Join or end the project's Legion outage. Only its own proven daemon may call this route; a bearer that proves no session is 400 ACTOR_KIND. The server chooses the outage's assignee and issue; each effect is idempotent. A join while another item's outage is open, and an end of an item whose join has not opened its issue, are 503 OUTAGE_NOT_READY and write nothing: each lands when the same write is sent again, under its own key, once the other has. A status write of the outage's issue that the parent-status rule refuses is 409 PARENT_STATUS_CONFLICT. " +
			"With DISPATCH_ISSUE_CREATE_SCOPE on, a join that opens the project's outage issue needs the project in DISPATCH_ISSUE_CREATE_OUTAGE_PROJECTS, since the daemon's token holds no issue-create: without it the join is 403 ISSUE_CREATE_SCOPE_REQUIRED naming issue-create, writes nothing and releases its key, so the same join opens the issue once the project is granted. A join to an open outage issue and an end need no grant." + issueCloseChecksText,
		Handler: s.postLegionOutage,
		Body:    requestBody{Kind: bodyJSON, Type: legionOutageInput{}},
		Shape: routeShape{
			Status: http.StatusOK, Response: legionOutageRecord{},
			Refusals: []routeAnswer{
				{Status: http.StatusConflict, Body: parentStatusConflictBody{}},
				{Status: http.StatusConflict, Body: errorBody{}},
				{Status: http.StatusServiceUnavailable, Body: errorBody{}},
			},
		},
		Scope: scopeProject, ProjectOf: projectPathProject, ProjectScopedCallers: true,
		Replay:    replayKeptOrRecovered(s, s.replayOutage),
		NoCommand: "The Legion daemon writes this operation from its durable outbox.",
		Refusals: []apicode.Refusal{
			undeclaredKeyRefusal, projectMissingRefusal, projectInputRefusal,
			{Condition: apicode.RoleHolderNotTheDaemon, Code: apicode.RoleHolderForbidden},
			{Condition: apicode.OutageNotYet, Code: apicode.OutageNotReady},
			{Condition: apicode.ProjectNotCovered, Code: apicode.ProjectScope},
			{Condition: apicode.OutageEffectReused, Code: apicode.KeyReused},
			{Condition: apicode.OutageCallerProvesNoSession, Code: apicode.ActorKind},
			parentStatusConflictRefusal,
			{Condition: apicode.OutageIssueWithoutGrant, Code: apicode.IssueCreateScopeRequired},
			{Condition: apicode.LegionOutageInputInvalid, Code: apicode.InvalidBody},
			valuePastBoundRefusal, bodyDecisionBlockRefusal,
			{Condition: apicode.LegionOutageEndedAgain, Code: apicode.IssueClosed},
			{Condition: apicode.StatusWriterNotPermitted, Code: apicode.StatusWriteNotPermitted},
			{Condition: apicode.ParentLockContended, Code: apicode.ParentContended},
			documentPastSizeBoundRefusal, documentNewerContentRefusal, documentServiceDownRefusal,
			{Condition: apicode.IssueChecksUnpassed, Code: apicode.IssueChecksNotPassing},
			{Condition: apicode.IssueChecksUnread, Code: apicode.IssueChecksUnreadable},
			{Condition: apicode.IssueCloseChecksChanged, Code: apicode.IssueChecksChanged},
			{Condition: apicode.IssueCloseBasisMoves, Code: apicode.IssueCloseBasisChanged},
		},
		RefusalForm: RefusalProblem,
	}
})
