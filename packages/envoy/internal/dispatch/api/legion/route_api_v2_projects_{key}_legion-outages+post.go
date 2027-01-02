package legion

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
<<<<<<< 4ed2100ed8ec8c0fc1821a65c70630d6beea8f14
		OwnerRules: []ownerrule.Rule{store.OwnerAttributesPullRequests, store.OwnerDerivesIssueEvents, store.OwnerFiltersIssueKeys, store.OwnerFindsMovedRankOrders, store.OwnerJudgesChecks, store.OwnerJudgesSpecForm, store.OwnerRecordsIssueWrites, store.OwnerRepairsIssueTree, store.OwnerStoresPullRequestHeads, store.OwnerWalksIssueTree, store.OwnerWritesTextReferences},
=======
		OwnerRules: []ownerrule.Rule{store.OwnerAttributesPullRequests, store.OwnerDerivesIssueEvents, store.OwnerFiltersIssueKeys, store.OwnerJudgesChecks, store.OwnerJudgesSpecForm, store.OwnerRecordsIssueWrites, store.OwnerRepairsIssueTree, store.OwnerStoresPullRequestHeads, store.OwnerWalksIssueTree, store.OwnerWritesTextReferences},
>>>>>>> 7d74987e09d8
		Method:     http.MethodPost, Pattern: "/projects/{key}/legion-outages", Caller: routing.Caller{Kind: routing.CallerProjectDaemon}, Versions: routing.OnlyV2,
		Internal: core.InternalAddress{Programs: []core.Program{core.LegionDaemon}, Pattern: "/projects/{key}/outages"},
		Sight:    routing.SightPath, FullMembersOnly: true,
		Resource: "legion-outages", Kind: routing.KindComputation,
		Description: "Join or end the project's Legion outage. Only its own proven daemon may call this route; a bearer that proves no session is 400 ACTOR_KIND. The server chooses the outage's assignee and issue; each effect is idempotent. A join while another item's outage is open, and an end of an item whose join has not opened its issue, are 503 OUTAGE_NOT_READY and write nothing: each lands when the same write is sent again, under its own key, once the other has. A status write of the outage's issue that the parent-status rule refuses is 409 PARENT_STATUS_CONFLICT. " +
			"With DISPATCH_ISSUE_CREATE_SCOPE on, a join that opens the project's outage issue needs the project in DISPATCH_ISSUE_CREATE_OUTAGE_PROJECTS, since the daemon's token holds no issue-create: without it the join is 403 ISSUE_CREATE_SCOPE_REQUIRED naming issue-create, writes nothing and releases its key, so the same join opens the issue once the project is granted. A join to an open outage issue and an end need no grant." + issuekit.IssueCloseChecksText,
		Recovery: core.RecoverableWrite[core.OutageRecovery]{Write: (&Server{Server: s}).postLegionOutage, Replay: (&Server{Server: s}).replayOutage, KeepsAnswer: true}.On(s),
		Body:     routing.RequestBody{Kind: routing.BodyJSON, Type: core.LegionOutageInput{}},
		Shape: core.RouteShape{
			Status: http.StatusOK, Response: core.LegionOutageRecord{},
			Refusals: []routing.StatusBody{
				{Status: http.StatusConflict, Body: core.ParentStatusConflictBody{}},
				{Status: http.StatusConflict, Body: apirefusal.ErrorBody{}},
				{Status: http.StatusServiceUnavailable, Body: apirefusal.ErrorBody{}},
			},
		},
		Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathProject, ProjectScopedCallers: true,
		NoCommand: "The Legion daemon writes this operation from its durable outbox.",
		Refusals: core.DocumentRefusals(core.SelectedPlanRefusals([]apicode.Refusal{
			core.UndeclaredKeyRefusal, core.OwnerBusyRefusal, core.ProjectMissingRefusal, core.ProjectInputRefusal, issues.GraphMovedRefusal, documentkit.TransactionPastBoundRefusal,
			{Condition: apicode.RoleHolderNotTheDaemon, Code: apicode.RoleHolderForbidden},
			{Condition: apicode.OutageNotYet, Code: apicode.OutageNotReady},
			core.ProjectNotCoveredRefusal,
			{Condition: apicode.RequestKeyReused, Code: apicode.KeyReused},
			{Condition: apicode.OutageCallerProvesNoSession, Code: apicode.ActorKind},
			issues.ParentStatusConflictRefusal,
			{Condition: apicode.OutageIssueWithoutGrant, Code: apicode.IssueCreateScopeRequired},
			{Condition: apicode.LegionOutageInputInvalid, Code: apicode.InvalidBody},
			core.ValuePastBoundRefusal, conversationkit.BodyDecisionBlockRefusal,
			{Condition: apicode.LegionOutageEndedAgain, Code: apicode.IssueClosed},
			{Condition: apicode.StatusWriterNotPermitted, Code: apicode.StatusWriteNotPermitted},
			{Condition: apicode.ParentLockContended, Code: apicode.ParentContended},
			core.DocumentPastSizeBoundRefusal,
			{Condition: apicode.IssueChecksUnpassed, Code: apicode.IssueChecksNotPassing},
			{Condition: apicode.IssueChecksUnread, Code: apicode.IssueChecksUnreadable},
			{Condition: apicode.IssueCloseChecksChanged, Code: apicode.IssueChecksChanged},
			{Condition: apicode.IssueCloseBasisMoves, Code: apicode.IssueCloseBasisChanged},
		}...)...),
	}
})
