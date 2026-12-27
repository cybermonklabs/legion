package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
<<<<<<< 05a4f6ee
		OwnerRules: []store.OwnerRule{store.OwnerDerivesIssueEvents, store.OwnerFiltersIssueKeys, store.OwnerJudgesSpecForm, store.OwnerMaintainsDocumentWork, store.OwnerReadsCILaneEvidence, store.OwnerReadsCIReceiptGaps, store.OwnerRecordsIssueWrites, store.OwnerRepairsIssueTree, store.OwnerStatesDerivedGraph, store.OwnerStoresPullRequestHeads, store.OwnerWalksIssueTree, store.OwnerWritesTextReferences},
||||||| d853902591c6066fe414bd7f2036c97f2a665487
		OwnerRules: []store.OwnerRule{store.OwnerDerivesIssueEvents, store.OwnerFiltersIssueKeys, store.OwnerJudgesSpecForm, store.OwnerRecordsIssueWrites, store.OwnerRepairsIssueTree, store.OwnerStoresPullRequestHeads, store.OwnerWalksIssueTree, store.OwnerWritesTextReferences},
=======
		OwnerRules: []store.OwnerRule{store.OwnerDerivesIssueEvents, store.OwnerFiltersIssueKeys, store.OwnerJudgesSpecForm, store.OwnerMaintainsDocumentAnchors, store.OwnerMaintainsDocumentWork, store.OwnerRecordsIssueWrites, store.OwnerRepairsIssueTree, store.OwnerStatesDerivedGraph, store.OwnerStoresPullRequestHeads, store.OwnerWalksIssueTree, store.OwnerWritesTextReferences},
>>>>>>> origin/legion/i19-e812
		Method:     http.MethodPost, Pattern: "/projects/{key}/legion-outages", Auth: authAny, Versions: onlyV2,
		Sight:    sightPath,
		Resource: "legion-outages", Kind: kindComputation,
		Description: "Join or end the project's Legion outage. Only its own proven daemon may call this route. The server chooses the outage's assignee and issue; each effect is idempotent. A join while another item's outage is open, and an end of an item whose join has not opened its issue, are 503 OUTAGE_NOT_READY and write nothing: each lands when the same write is sent again, under its own key, once the other has. " +
			"With DISPATCH_ISSUE_CREATE_SCOPE on, a join that opens the project's outage issue needs the project in DISPATCH_ISSUE_CREATE_OUTAGE_PROJECTS, since the daemon's token holds no issue-create: without it the join is 403 ISSUE_CREATE_SCOPE_REQUIRED naming issue-create, writes nothing and releases its key, so the same join opens the issue once the project is granted. A join to an open outage issue and an end need no grant." + issueCloseChecksText,
		Handler: s.postLegionOutage,
		Body:    requestBody{Kind: bodyJSON, Type: legionOutageInput{}},
		Shape: routeShape{
			Status: http.StatusOK, Response: legionOutageRecord{},
			Refusals: []routeAnswer{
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
			{Condition: apicode.OutageIssueWithoutGrant, Code: apicode.IssueCreateScopeRequired},
			{Condition: apicode.IssueChecksUnpassed, Code: apicode.IssueChecksNotPassing},
			{Condition: apicode.IssueChecksUnread, Code: apicode.IssueChecksUnreadable},
			{Condition: apicode.IssueCloseChecksChanged, Code: apicode.IssueChecksChanged},
			{Condition: apicode.IssueCloseBasisMoves, Code: apicode.IssueCloseBasisChanged},
		},
	}
})
