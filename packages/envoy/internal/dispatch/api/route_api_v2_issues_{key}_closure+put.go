package api

import (
	"bytes"
	"encoding/json"
	"net/http"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiissues "github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	endpoint := &server{Server: s}
	return core.RouteRow{
		Method: http.MethodPut, Pattern: "/issues/{key}/closure", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightPathForAPI, Scope: core.ScopeProjectForAPI, ProjectOf: core.ProjectPathIssueForAPI,
		Description: "Close an open issue, withdraw its open asks and release its claim. A bearer names its session in actor. " +
			"The same transaction sets optional fields or moves open children, and stores reason as an ordinary issue message. " +
			"Fields go without child options. include_children closes open descendants with the issue, while unlink_children " +
			"unlinks up to 1,023 open direct children, with 400 CAP_EXCEEDED beyond that limit. expected_sequence fences the write on the issue's sequence. " +
			"Reason accepts the full message body limit. A reason above the event body limit appears only in the message. " +
			"Returns the issue, changed issues and reason_message_id when it stored a reason. " +
			apiissues.ChildStatusRightsText + apiissues.DependencyConflictText,
		Handler: endpoint.putIssueClosureV2, Resource: "closure", Kind: core.KindSingletonForAPI, Key: "{key}",
		Body: core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: IssueClosureInput{}},
		Shape: core.RouteShape{
			Status: http.StatusOK, Response: core.IssueStateAnswer{},
			Refusals: []core.RouteAnswer{{Status: http.StatusConflict, Body: core.ParentStatusConflictBody{}}},
		},
		VisibleIssueRecipients: true,
		Replay:                 core.ReplayRecovered(s, endpoint.replayIssueClosure),
		Refusals: core.DocumentRefusals(core.SelectedPlanRefusals(
			core.UndeclaredKeyRefusal, core.IssueMissingRefusal, core.IssueClosedRefusal, apiissues.ParentLoopRefusal,
			core.ParentStatusConflictRefusal, core.GraphMovedRefusal, core.RankInvalidRefusal,
			core.MessageInvalidRefusal, core.MessageInputRefusal, core.ValuePastBoundRefusal, core.BodyDecisionBlockRefusal,
			core.ProjectNotCoveredRefusal, core.AssigneeNotSignedInRefusal, core.PriorityInvalidRefusal, core.LabelsInvalidRefusal,
			apicode.Refusal{Condition: apicode.JSONBodyInvalid, Code: apicode.InvalidJSON},
			apicode.Refusal{Condition: apicode.PriorityZeroWithoutP0Scope, Code: apicode.OAuthScopeRequired},
			apicode.Refusal{Condition: apicode.AdvancesInvalid, Code: apicode.AdvancesInput},
			apicode.Refusal{Condition: apicode.ComponentsInvalid, Code: apicode.ComponentsInput},
			apicode.Refusal{Condition: apicode.DueDateInvalid, Code: apicode.DueDateInput},
			apicode.Refusal{Condition: apicode.IssueInputInvalid, Code: apicode.InvalidIssue},
			apicode.Refusal{Condition: apicode.ParentInvalid, Code: apicode.ParentInput},
			apicode.Refusal{Condition: apicode.ParentChainTooDeep, Code: apicode.ParentTooDeep},
			apicode.Refusal{Condition: apicode.StatusChangeOptionsInvalid, Code: apicode.StatusChangeInput},
			apicode.Refusal{Condition: apicode.StatusWriterNotPermitted, Code: apicode.StatusWriteNotPermitted},
			apicode.Refusal{Condition: apicode.LegionLabelRemovalNotPermitted, Code: apicode.LegionLabelNotPermitted},
			apicode.Refusal{Condition: apicode.IssueSequenceMoved, Code: apicode.IssueChanged},
			apicode.Refusal{Condition: apicode.ParentLockContended, Code: apicode.ParentContended},
			apicode.Refusal{Condition: apicode.RankPlacementContended, Code: apicode.RankContended},
			apicode.Refusal{Condition: apicode.IssueChecksUnpassed, Code: apicode.IssueChecksNotPassing},
			apicode.Refusal{Condition: apicode.IssueChecksUnread, Code: apicode.IssueChecksUnreadable},
			apicode.Refusal{Condition: apicode.IssueCloseChecksChanged, Code: apicode.IssueChecksChanged},
			apicode.Refusal{Condition: apicode.IssueCloseBasisMoves, Code: apicode.IssueCloseBasisChanged},
			apicode.Refusal{Condition: apicode.AdvancesRevisionMoved, Code: apicode.AdvancesRevision},
			apicode.Refusal{Condition: apicode.ExternalLinkHeld, Code: apicode.ExternalLinkTaken},
			apicode.Refusal{Condition: apicode.ExternalURLInvalid, Code: apicode.InvalidURL},
			apicode.Refusal{Condition: apicode.IssueRouteInvalid, Code: apicode.RouteInvalid},
		)...),
	}
})

func (s *server) putIssueClosureV2(w http.ResponseWriter, r *http.Request) {
	var input *IssueClosureInput
	decoder := json.NewDecoder(bytes.NewReader(core.V2BodyBytes(r)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&input); err != nil {
		s.WriteHandlerError(w, r, core.Errorf(apicode.InvalidJSON, "invalid closure body: %s", err))
		return
	}
	if input == nil {
		s.WriteHandlerError(w, r, core.Errorf(apicode.InvalidJSON, "a closure body must be a JSON object"))
		return
	}
	writer, err := s.RequestWriter(r, issueStateActor(input.Actor))
	if err != nil {
		s.WriteAuthenticationError(w, r, err)
		return
	}
	change, err := core.ParseStatusChange(core.StatusChangeInput{
		Status: "done", IncludeChildren: input.IncludeChildren, UnlinkChildren: input.UnlinkChildren, ExpectedSeq: input.ExpectedSeq,
	})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if input.Fields != nil && (input.IncludeChildren || input.UnlinkChildren) {
		s.WriteHandlerError(w, r, core.Errorf(apicode.StatusChangeInput, "fields go with a close that writes only the named issue"))
		return
	}
	r = r.WithContext(core.ShareGitHubFacts(r.Context()))
	s.UnderDecodedWriteSchema(w, r, func(w http.ResponseWriter, r *http.Request) {
		var body, reason *string
		if input.Reason != nil {
			note := core.CreateMessageInput{Body: *input.Reason}
			if _, err := core.ValidateCreateMessage(&note); err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
			body = &note.Body
			if text.Units16(note.Body) <= contracts.DispatchEventBodyMax {
				reason = body
			}
		}
		run := &issueStateRun{
			server: s, key: r.PathValue("key"), change: change, reason: reason, reasonBody: body,
			fields: input.Fields, writer: writer, requireOpen: true,
			callerName: apiissues.StatusChangeCallerName(writer.Actor), outliving: core.OutlivingTheClient(r),
			adviceRoute: core.RouteName(r.Context()),
		}
		answer, err := run.write(r.Context())
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		(&apiissues.Server{Server: s.Server}).WriteIssueStateAnswer(w, r, answer)
	})
}
