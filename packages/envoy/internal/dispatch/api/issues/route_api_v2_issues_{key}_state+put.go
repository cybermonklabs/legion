package issues

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"

	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Going: goingapi.Declared{Row: "Set the state of", Words: map[string]string{"expected_sequence": "sequence", "include_children": "with its sub-issues", "include_parent": "with its parent", "unlink_children": "unlinking its sub-issues"}, Arms: []goingapi.Arm{{Value: "backlog", Example: "put this and its sub-issues back in the backlog"}, {Value: "done", Example: "close DEMO-12 and everything under it"}, {Value: "icebox", Example: "move this and everything under it to the icebox"}, {Value: "in_progress", Example: "start this along with its sub-issues"}, {Value: "needs_review", Example: "send this and its sub-issues for review"}, {Value: "retro", Example: "move this to retro with its parent"}, {Value: "testing", Example: "mark this and its sub-issues ready for testing"}, {Value: "todo", Example: "move this to todo and unlink its sub-issues"}, {Value: "triage", Example: "send this and everything under it back to triage"}}, Same: "PATCH /issues/{key}", Beyond: []string{"include_children", "include_parent", "unlink_children"}, Evented: true},

		Method: http.MethodPut, Pattern: "/issues/{key}/state", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight:      routing.SightPath,
		OwnerRules: []ownerrule.Rule{store.OwnerFindsMovedRankOrders, store.OwnerJudgesChecks},
		Description: "Set an issue's state, recording an optional reason in the same write as the state " +
			"and any option moves, a bearer naming its session in actor. state: backlog puts it on the " +
			"backlog; state: done closes it, withdrawing open asks and releasing its claim; every state " +
			"the Legion lifecycle holds is taken. reason is posted as an ordinary issue message in the " +
			"same transaction; omitted or null posts none. " +
			core.RouteDescriptionNumbers.Sprintf("A reason longer than the %d-unit event body limit, measured in UTF-16 units, is 400 CAP_EXCEEDED. ",
				contracts.DispatchEventBodyMax) +
			"include_children moves open issues below with " +
			"it; unlink_children makes open direct children roots, at most 1,023 of them in one write, else 400 " +
			"CAP_EXCEEDED; expected_sequence fences the write on " +
			"the issue's sequence; dry_run plans without writing. A body equal to the present state from " +
			"the caller who set it with no relatives moving answers 200 and writes nothing. " +
			ChildStatusRightsText + DependencyConflictText +
			"Answers the issue and changed. 400 STATE_INVALID for an unrecognized state, 409 PARENT_STATUS_CONFLICT " +
			"when a close would leave open issues below, 409 ISSUE_CHANGED when expected_sequence is " +
			"stale, 404 ISSUE_NOT_FOUND.",
		Recovery: core.RecoverableWrite[core.IssueStateRecovery]{Write: (&Server{Server: s}).putIssueStateV2, Replay: (&Server{Server: s}).replayIssueState}.On(s),
		Resource: "state", Kind: routing.KindState,
		Body: routing.RequestBody{Kind: routing.BodyStateUnion, Arms: requestkit.IssueStateArms()},
		Shape: core.RouteShape{
			Status: http.StatusOK, Response: core.StatusChangeAnswer{},
			Refusals: []routing.StatusBody{{Status: http.StatusConflict, Body: core.ParentStatusConflictBody{}}},
		},
		Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathIssue,
		Refusals: core.DocumentRefusals(core.SelectedPlanRefusals(
			core.UndeclaredKeyRefusal, core.OwnerBusyRefusal, documentkit.IssueMissingRefusal, core.IssueClosedRefusal, ParentLoopRefusal,
			core.IssueStatusInvalidRefusal, ParentStatusConflictRefusal, GraphMovedRefusal,
			conversationkit.MessageInvalidRefusal, conversationkit.MessageInputRefusal, core.ValuePastBoundRefusal, conversationkit.BodyDecisionBlockRefusal,
			apicode.Refusal{Condition: apicode.StatusChangeOptionsInvalid, Code: apicode.StatusChangeInput},
			apicode.Refusal{Condition: apicode.StatusWriterNotPermitted, Code: apicode.StatusWriteNotPermitted},
			core.ProjectNotCoveredRefusal,
			apicode.Refusal{Condition: apicode.IssueSequenceMoved, Code: apicode.IssueChanged},
			apicode.Refusal{Condition: apicode.ParentLockContended, Code: apicode.ParentContended},
			apicode.Refusal{Condition: apicode.IssueChecksUnpassed, Code: apicode.IssueChecksNotPassing},
			apicode.Refusal{Condition: apicode.IssueChecksUnread, Code: apicode.IssueChecksUnreadable},
			apicode.Refusal{Condition: apicode.IssueCloseChecksChanged, Code: apicode.IssueChecksChanged})...),
	}
})
