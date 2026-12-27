package api

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
<<<<<<< 05a4f6ee
		OwnerRules: []store.OwnerRule{store.OwnerDerivesIssueEvents, store.OwnerFiltersIssueKeys, store.OwnerJudgesSpecForm, store.OwnerMaintainsDocumentWork, store.OwnerPlacesIssueRanks, store.OwnerReadsCILaneEvidence, store.OwnerReadsCIReceiptGaps, store.OwnerRecordsIssueWrites, store.OwnerRefreshesLinkedPullRequests, store.OwnerRepairsIssueTree, store.OwnerStatesDerivedGraph, store.OwnerStoresPullRequestHeads, store.OwnerWalksIssueTree, store.OwnerWritesTextReferences},
||||||| d853902591c6066fe414bd7f2036c97f2a665487
		OwnerRules: []store.OwnerRule{store.OwnerDerivesIssueEvents, store.OwnerFiltersIssueKeys, store.OwnerJudgesSpecForm, store.OwnerPlacesIssueRanks, store.OwnerRecordsIssueWrites, store.OwnerRefreshesLinkedPullRequests, store.OwnerRepairsIssueTree, store.OwnerStatesDerivedGraph, store.OwnerStoresPullRequestHeads, store.OwnerWalksIssueTree, store.OwnerWritesTextReferences},
=======
		OwnerRules: []store.OwnerRule{store.OwnerDerivesIssueEvents, store.OwnerFiltersIssueKeys, store.OwnerJudgesSpecForm, store.OwnerMaintainsDocumentAnchors, store.OwnerMaintainsDocumentWork, store.OwnerPlacesIssueRanks, store.OwnerRecordsIssueWrites, store.OwnerRefreshesLinkedPullRequests, store.OwnerRepairsIssueTree, store.OwnerStatesDerivedGraph, store.OwnerStoresPullRequestHeads, store.OwnerWalksIssueTree, store.OwnerWritesTextReferences},
>>>>>>> origin/legion/i19-e812
		Method:     http.MethodPatch, Pattern: "/issues/{key}", Auth: authAny, Versions: onlyV2,
		Sight: sightPath,
		Description: fmt.Sprintf("Change an issue, a bearer naming its session in actor: title (over %d "+
			"characters is 400 CAP_EXCEEDED), status, priority, labels (or labels_add, which adds to the labels the "+
			"issue holds when the write commits rather than replacing them; not with labels), route, parent, "+
			"needs, blocked_by, advances (with advances_revision, the revision the read gave, for a whole-set write), rank, "+
			"assignee (the email of a person who has signed in, or null), external_links, repo, "+
			"due_date (YYYY-MM-DD, 0001-01-01 to 9999-12-31, or null to clear; a day in the past is taken; any other "+
			"value is 400 DUE_DATE_INPUT; refused 409 ISSUE_CLOSED on a closed issue and 400 STATUS_CHANGE_INPUT beside "+
			"status-change options) or "+
			"components; design_gates, the whole set of documents its "+
			"design-gate steps record, step one of decisions, criteria and spec, "+
			"artifact_id the document that step's gate recorded and holds whether the deployment's gate holds the "+
			"issue's tree on that step (left out or null, stored as null, which the superseded_approval advice answers "+
			"by the project's gated_steps), or [] for none; a design_gates write of any set appends no event and "+
			"notifies nobody; and "+
			"refuse_open_foreign_children, true beside a status of "+
			"retro or done, which the Legion daemon's acceptance writes send: while a child of another project is open "+
			"(any status but done and icebox), the write changes nothing and is 409 FOREIGN_CHILD_OPEN, naming in "+
			"issues, in key order, each such child but one of a private project that the "+
			"request's credential, naming one project, does not name, so issues can be empty. A design_gates step "+
			"named twice, "+
			"or an empty artifact_id, and refuse_open_foreign_children beside any other status, are "+
			"400 INVALID_ISSUE. "+
			limitedAssigneeDescription+
			"needs_add and needs_remove are each a list of issue keys whose blocked-by links "+
			"the write adds or removes when it commits, keeping every other link the issue holds. Neither goes with a "+
			"non-null needs or blocked_by, and a key in both is 400 "+
			"BLOCKED_BY_INPUT. An added key no issue holds or that the request's credential does not see, "+
			"and the issue itself, are 400 BLOCKED_BY_INPUT, and a key that would make the issue wait "+
			"on itself is 409 ISSUE_CYCLE. A removed key that is missing, hidden or not held changes nothing "+
			"and does not free a place in the final link count. A closed issue refuses both (409 "+
			"ISSUE_CLOSED), and so do status-change options (400 STATUS_CHANGE_INPUT). A write of either alone that "+
			"changes no link leaves the sequence and timestamp unchanged and appends no event. The answer to a write that carries either holds needs_change "+
			"{added, removed}: the keys the write added and the keys it removed, each sorted, [] when none, also when "+
			"the write changed nothing. The answer to any other write has no needs_change. "+
			"Closing the issue (status done) withdraws the open asks it holds, each recorded resolved with resolution "+
			"kind withdrawn naming the closer, and releases its claim; reopening it opens those asks again. "+
			"expected_sequence makes the write conditional: 409 ISSUE_CHANGED when the issue's last event is no longer "+
			"that sequence. A parent that would make the issue its own ancestor, and a parent or dependency in needs or blocked_by that would "+
			"make it wait on itself, are 409 ISSUE_CYCLE. In a project that DISPATCH_PARENT_STATUS_RULE_PROJECTS lists, "+
			"a close while an issue below is open, and a move of an open issue under a closed issue "+
			"that is, or has above it, a closed issue of such a project, are 409 PARENT_STATUS_CONFLICT; a reopen "+
			"moves each closed issue above it of such a project to in_progress in the same write. "+
			childReopenRuleText+
			acceptanceUndoRuleText+childStatusRightsText+legionLabelRightsText+
			"Without status-change options, answers the issue with advice; a patch that "+
			"changes nothing appends no event. "+blockerListText+
			"A non-null needs takes precedence unless both names carry identical JSON bytes, which are read "+
			"and refused as blocked_by. Equal decoded lists with different whitespace or escape bytes select "+
			"needs. Invalid selected needs is 400 NEEDS_INPUT. A null under either name is taken as absent: "+
			"a null needs leaves blocked_by to decide, and with both null or absent the list stays as it is. "+
			"With include_children, unlink_children, include_parent or dry_run true, "+
			"send status and optionally expected_sequence and actor; an option sent as "+
			"false asks for nothing and is taken as absent. Legacy include_parent true keeps the "+
			"resuming status-change form across server builds but does not add an ancestor move. The server checks "+
			"the plan, then changes each affected issue in a separate transaction, keeping the sequence fence and "+
			"the progress of a keyed attempt. A dry run returns the plan without writing."+closeBasisPreviewText+" "+
			"A refusal of the status change carries the changes that committed before it, but one "+
			"answered before the options are read carries no changed. Dispatch checks permission for each "+
			"planned status change before writing anything and checks again under each step's locks. "+
			"When the request's credential names one project, "+
			"the status-change form leaves out each issue of a private project that the credential does not name, "+
			"and each issue that it reaches only through such an issue (a descendant below it): it does not "+
			"move or unlink those issues, and neither its answer nor its dry run names them, and "+
			"the issues of a 409 PARENT_STATUS_CONFLICT leave out such an issue, so they can be empty. A priority of "+
			"0 needs the p0 scope or the project's registered controller on its own broker credential when the write "+
			"makes the issue's own priority 0. Without either, the write is 403 OAUTH_SCOPE_REQUIRED naming p0, under a "+
			"WWW-Authenticate challenge for p0, before the refusals that read the issue (409 ISSUE_CHANGED and 409 "+
			"ISSUE_CLOSED among them), and writes no field of the issue and no event of it. An issue with no "+
			"priority of its own takes the priority of the nearest issue above it that has one (resolved_priority). "+
			"A move under a parent that changes the issue from non-P0 to inherited P0 needs the p0 scope unless "+
			"the written project's registered controller uses its own broker credential. A clear of the issue's "+
			"own priority (priority null) needs the p0 scope when the issue goes from non-P0 to inherited P0, unless "+
			"the written project's registered controller uses its own broker credential. Non-P0 means a resolved "+
			"priority of 1 to 3 or none. Each descendant that takes its priority through the issue also becomes "+
			"P0. The controller's credential must prove the registered session, and Dispatch binds a controller for P0 "+
			"only when its project's daemon, running under dispatch_token_broker with controller_p0 on, publishes it. Without either authority, Dispatch "+
			"refuses such a move or clear at the same step as setting priority 0. It returns 403 OAUTH_SCOPE_REQUIRED "+
			"with a WWW-Authenticate challenge for p0 and writes no issue field or event. The check reads the whole "+
			"chain above the issue as the write leaves it, its issues of projects the credential cannot see included. "+
			"A move that leaves each resolved priority as it was needs no scope, as "+
			"a move of an issue that keeps a priority of its own does, and a move that sets no parent (parent null) "+
			"needs no p0 either, since a detach only turns a priority that the issue took from above into none; nor "+
			"does unlink_children, since a child it makes a root keeps its own priority and a child with none then "+
			"takes none. For a close that names priority 0, clears the issue's own priority or names a parent, from "+
			"a credential without p0, the write checks the issue's priorities and controller authority before it "+
			"settles the issue's documents. If the priority or controller changes after that read, a close can settle "+
			"the documents and then be refused. A write that keeps "+
			"priority 0 on an issue that holds it, lowers it or sets 1 to 3 needs no scope; a priority that an issue "+
			"above the issue has is none of its own. "+issueRankText+" "+
			"404 ISSUE_NOT_FOUND."+issueCloseChecksText, contracts.IssueTitleMax),
		Handler:  s.patchIssueV2,
		Resource: "issues", Kind: kindItem, Key: "{key}",
		Body: requestBody{Kind: bodyJSON, Type: patchIssueV2Input{}},
		Shape: routeShape{
			Status: http.StatusOK, Response: issuePatchAnswer{}, Advice: writeAdvice{},
			Also: []routeAnswer{{Status: http.StatusOK, Body: statusChangeAnswer{}}},
			Refusals: []routeAnswer{
				{Status: http.StatusConflict, Body: foreignChildOpenError{}},
				{Status: http.StatusConflict, Body: parentStatusConflictBody{}},
				{Status: http.StatusConflict, Body: statusChangeConflict{}},
				// or the status change itself answers one at (refuseStatusChangeKey,
				{Status: http.StatusConflict, Body: statusChangeRefusal{}},
				{Status: http.StatusBadRequest, Body: statusChangeRefusal{}},
				{Status: http.StatusUnauthorized, Body: statusChangeRefusal{}},
				{Status: http.StatusForbidden, Body: statusChangeRefusal{}},
				{Status: http.StatusNotFound, Body: statusChangeRefusal{}},
				{Status: http.StatusUnprocessableEntity, Body: statusChangeRefusal{}},
				{Status: http.StatusTooManyRequests, Body: statusChangeRefusal{}},
				{Status: http.StatusInternalServerError, Body: statusChangeRefusal{}},
				{Status: http.StatusServiceUnavailable, Body: statusChangeRefusal{}},
			},
		},
		Scope: scopeProject, ProjectOf: projectPathIssue,
		KeyedFor: s.patchIssueKeyedRoute,
		Refusals: documentRefusals(issueFieldRefusals(
			issueMissingRefusal, parentLoopRefusal, dependencyLoopRefusal, issueClosedRefusal,
			sessionOutsideProjectRefusal, envoyUnreachableRefusal,
			apicode.Refusal{Condition: apicode.IssueChecksUnpassed, Code: apicode.IssueChecksNotPassing},
			apicode.Refusal{Condition: apicode.IssueChecksUnread, Code: apicode.IssueChecksUnreadable},
			apicode.Refusal{Condition: apicode.IssueCloseChecksChanged, Code: apicode.IssueChecksChanged},
			apicode.Refusal{Condition: apicode.IssueCloseBasisMoves, Code: apicode.IssueCloseBasisChanged},
			apicode.Refusal{Condition: apicode.OpenForeignChild, Code: apicode.ForeignChildOpen},
			apicode.Refusal{Condition: apicode.AdvancesRevisionMoved, Code: apicode.AdvancesRevision},
			apicode.Refusal{Condition: apicode.ExternalLinkHeld, Code: apicode.ExternalLinkTaken},
			issueStatusInvalidRefusal,
			parentStatusConflictRefusal,
			apicode.Refusal{Condition: apicode.StatusWriterNotPermitted, Code: apicode.StatusWriteNotPermitted},
			apicode.Refusal{Condition: apicode.LegionLabelRemovalNotPermitted, Code: apicode.LegionLabelNotPermitted},
			apicode.Refusal{Condition: apicode.StatusChangeOptionsInvalid, Code: apicode.StatusChangeInput},
			apicode.Refusal{Condition: apicode.ExternalURLInvalid, Code: apicode.InvalidURL},
			apicode.Refusal{Condition: apicode.IssueSequenceMoved, Code: apicode.IssueChanged},
			apicode.Refusal{Condition: apicode.ParentLockContended, Code: apicode.ParentContended},
			rankInvalidRefusal,
			apicode.Refusal{Condition: apicode.RankPlacementContended, Code: apicode.RankContended},
			apicode.Refusal{Condition: apicode.IssueRouteInvalid, Code: apicode.RouteInvalid},
		)...),
	}
})
