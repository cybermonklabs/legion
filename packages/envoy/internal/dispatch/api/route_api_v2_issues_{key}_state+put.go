package api

import (
	"net/http"

	"github.com/sjawhar/envoy/dispatchwire/issues"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		OwnerRules: []store.OwnerRule{store.OwnerDerivesIssueEvents, store.OwnerFiltersIssueKeys, store.OwnerJudgesSpecForm, store.OwnerMaintainsRankOrders, store.OwnerPlacesIssueRanks, store.OwnerReadsIssueEligibility, store.OwnerRecordsIssueWrites, store.OwnerRepairsIssueTree, store.OwnerStoresPullRequestHeads, store.OwnerWalksIssueTree, store.OwnerWritesTextReferences, store.OwnerJudgesChecks, store.OwnerMaintainsDocumentAnchors, store.OwnerMaintainsDocumentWork},
		Method:     http.MethodPut, Pattern: "/issues/{key}/state", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightPathForAPI,
		Description: "Set an issue's state, recording an optional reason in the same write as the state " +
			"and any option moves, a bearer naming its session in actor. state: backlog puts it on the " +
			"backlog; state: done closes it, withdrawing open asks and releasing its claim; every state " +
			"the Legion lifecycle holds is taken. reason is posted as an ordinary issue message in the " +
			"same transaction; omitted or null posts none. " +
			core.RouteDescriptionNumbers.Sprintf("A reason longer than the %d-unit event body limit, measured in UTF-16 units, is 400 CAP_EXCEEDED. ",
				contracts.DispatchEventBodyMax) +
			"include_children moves open issues below with " +
			"it; unlink_children makes open direct children roots; expected_sequence fences the write on " +
			"the issue's sequence; dry_run plans without writing. A body equal to the present state from " +
			"the caller who set it with no relatives moving answers 200 and writes nothing. " +
			childStatusRightsText +
			"Answers the issue and changed. 400 STATE_INVALID for an unrecognized state, 409 PARENT_STATUS_CONFLICT " +
			"when a close would leave open issues below, 409 ISSUE_CHANGED when expected_sequence is " +
			"stale, 404 ISSUE_NOT_FOUND.",
		Handler:  (&server{Server: s}).putIssueStateV2,
		Resource: "state", Kind: core.KindStateForAPI,
		Body: core.RequestBodyForAPI{Kind: core.BodyStateUnionForAPI, Arms: map[string]any{
			"triage": issues.StateInput{}, "icebox": issues.StateInput{}, "backlog": issues.StateInput{},
			"todo": issues.StateInput{}, "in_progress": issues.StateInput{}, "testing": issues.StateInput{},
			"needs_review": issues.StateInput{}, "retro": issues.StateInput{}, "done": issues.StateInput{},
		}},
		Shape: core.RouteShape{
			Status: http.StatusOK, Response: core.StatusChangeAnswer{},
			Refusals: []core.RouteAnswer{{Status: http.StatusConflict, Body: core.ParentStatusConflictBody{}}},
		},
		Scope: core.ScopeProjectForAPI, ProjectOf: core.ProjectPathIssueForAPI,
		Replay: core.ReplayRecovered(s, (&server{Server: s}).replayIssueState),
		Refusals: core.DocumentRefusals(
			core.UndeclaredKeyRefusal, core.IssueMissingRefusal, core.IssueClosedRefusal, parentLoopRefusal,
			core.IssueStatusInvalidRefusal, parentStatusConflictRefusal,
			core.MessageInvalidRefusal, core.MessageInputRefusal, core.ValuePastBoundRefusal, core.BodyDecisionBlockRefusal,
			apicode.Refusal{Condition: apicode.StatusChangeOptionsInvalid, Code: apicode.StatusChangeInput},
			apicode.Refusal{Condition: apicode.StatusWriterNotPermitted, Code: apicode.StatusWriteNotPermitted},
			apicode.Refusal{Condition: apicode.IssueSequenceMoved, Code: apicode.IssueChanged},
			apicode.Refusal{Condition: apicode.ParentLockContended, Code: apicode.ParentContended},
			apicode.Refusal{Condition: apicode.IssueChecksUnpassed, Code: apicode.IssueChecksNotPassing},
			apicode.Refusal{Condition: apicode.IssueChecksUnread, Code: apicode.IssueChecksUnreadable},
			apicode.Refusal{Condition: apicode.IssueCloseChecksChanged, Code: apicode.IssueChecksChanged},
		),
	}
})
