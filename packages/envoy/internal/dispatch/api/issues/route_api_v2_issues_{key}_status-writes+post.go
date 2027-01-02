package issues

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
<<<<<<< 4ed2100ed8ec8c0fc1821a65c70630d6beea8f14
		OwnerRules: []ownerrule.Rule{store.OwnerAttributesPullRequests, store.OwnerDerivesIssueEvents, store.OwnerFiltersIssueKeys, store.OwnerFindsMovedRankOrders, store.OwnerJudgesChecks, store.OwnerJudgesSpecForm, store.OwnerPlacesIssueRanks, store.OwnerRecordsIssueWrites, store.OwnerRepairsIssueTree, store.OwnerStatesDerivedGraph, store.OwnerStoresPullRequestHeads, store.OwnerWalksIssueTree, store.OwnerWritesTextReferences},
=======
		OwnerRules: []ownerrule.Rule{store.OwnerAttributesPullRequests, store.OwnerDerivesIssueEvents, store.OwnerFiltersIssueKeys, store.OwnerJudgesChecks, store.OwnerJudgesSpecForm, store.OwnerPlacesIssueRanks, store.OwnerRecordsIssueWrites, store.OwnerRepairsIssueTree, store.OwnerStatesDerivedGraph, store.OwnerStoresPullRequestHeads, store.OwnerWalksIssueTree, store.OwnerWritesTextReferences},
>>>>>>> 7d74987e09d8
		Method:     http.MethodPost, Pattern: "/issues/{key}/status-writes", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightPath, FullMembersOnly: true,
		Description: "Write an issue's status as PATCH /api/v2/issues/{key} writes it, marked with a UUID of the " +
			"caller's own that the write stores on its own issue event, so the caller can tell that event from " +
			"any other write's. The body is {status, expected_sequence, write_id, actor}, a bearer naming its " +
			"session in actor. status, expected_sequence and write_id are required: a body without one of them, " +
			"or whose write_id is no UUID (36 characters, version 1 to 8, the RFC 9562 variant), is " +
			"400 STATUS_WRITE_INPUT and writes nothing. The write is fenced: 409 ISSUE_CHANGED when the issue's " +
			"last event is no longer expected_sequence. The issue.updated (issue.closed for a close) that the write " +
			"appends carries write_id as it was sent; no other event carries it, not the asks' events of a close or " +
			"a reopen, which come before the status event, nor the parent's, so the marked event is not always the one " +
			"right after expected_sequence. Dispatch stores a given write_id on at " +
			"most one event: a write whose write_id an event already carries, on this issue or another, is " +
			"409 WRITE_ID_TAKEN and writes no event, and a repeat under the first request's Idempotency-Key is " +
			"answered that request's stored answer. Dispatch judges the fence first, so a write that " +
			"event_write_ids' primary key refuses stood at its issue's last event, and the event that carries its " +
			"write_id stands at or below expected_sequence, or on another issue. Answers 200 the issue with advice, " +
			"as the PATCH does. The project check of a credential that names one project is the PATCH's too. Every " +
			"other answer is the PATCH's own for a status write: a status that is none of the " +
			"statuses is 400 INVALID_STATUS and a blank one 400 INVALID_ISSUE; done on a closed issue is " +
			"409 ISSUE_CLOSED; a done of an issue of a project DISPATCH_PARENT_STATUS_RULE_PROJECTS lists while an issue " +
			"below it is open is 409 PARENT_STATUS_CONFLICT, and a reopen moves each closed issue of such a project above " +
			"it to in_progress in the same write; a parent that moved at every lock attempt is 409 PARENT_CONTENDED. " +
			childReopenRuleText +
			ChildStatusRightsText +
			"Closing the issue (status done) withdraws its open asks and " +
			"releases its claim; reopening it opens those asks again. 404 ISSUE_NOT_FOUND. The Legion " +
			"daemon calls this route, and a build without it answers its router's 404 NO_ROUTE." + issuekit.IssueCloseChecksText,
		Handler:     (&Server{Server: s}).createIssueStatusWrite,
		GoingExempt: "the Legion daemon's marked status write, which no agent's command makes",
		Resource:    "status-writes", Kind: routing.KindCollection,
		Body: routing.RequestBody{Kind: routing.BodyJSON, Type: issueStatusWriteInput{}},
		Shape: core.RouteShape{
			Status: http.StatusOK, Response: model.Issue{}, Advice: displaymodel.WriteAdvice{},
			Refusals: []routing.StatusBody{
				{Status: http.StatusConflict, Body: core.ParentStatusConflictBody{}},
				{Status: http.StatusServiceUnavailable, Body: apirefusal.ErrorBody{}},
			},
		},
		Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathIssue,
		Refusals: core.DocumentRefusals(core.SelectedPlanRefusals(
			core.UndeclaredKeyRefusal, core.OwnerBusyRefusal, documentkit.IssueMissingRefusal, core.IssueClosedRefusal, core.IssueStatusInvalidRefusal,
			ParentStatusConflictRefusal, GraphMovedRefusal,
			apicode.Refusal{Condition: apicode.IssueChecksUnpassed, Code: apicode.IssueChecksNotPassing},
			apicode.Refusal{Condition: apicode.IssueChecksUnread, Code: apicode.IssueChecksUnreadable},
			apicode.Refusal{Condition: apicode.IssueCloseChecksChanged, Code: apicode.IssueChecksChanged},
			apicode.Refusal{Condition: apicode.IssueCloseBasisMoves, Code: apicode.IssueCloseBasisChanged},
			apicode.Refusal{Condition: apicode.StatusWriterNotPermitted, Code: apicode.StatusWriteNotPermitted},
			apicode.Refusal{Condition: apicode.StatusWriteInputInvalid, Code: apicode.StatusWriteInput},
			apicode.Refusal{Condition: apicode.WriteIDCarried, Code: apicode.WriteIDTaken},
			apicode.Refusal{Condition: apicode.IssueInputInvalid, Code: apicode.InvalidIssue},
			apicode.Refusal{Condition: apicode.IssueSequenceMoved, Code: apicode.IssueChanged},
			apicode.Refusal{Condition: apicode.ParentLockContended, Code: apicode.ParentContended},
		)...),
	}
})

type issueStatusWriteInput struct {
	Status      *string      `json:"status" closedset:"issue_status" required:"true"`
	ExpectedSeq *int64       `json:"expected_sequence" required:"true"`
	WriteID     string       `json:"write_id" required:"true"`
	Actor       *model.Actor `json:"actor"`
}

func (input issueStatusWriteInput) refusal() error {
	switch {
	case input.Status == nil:
		return core.Errorf(apicode.StatusWriteInput, "status is required")
	case input.ExpectedSeq == nil:
		return core.Errorf(apicode.StatusWriteInput, "expected_sequence is required: the write is fenced at the sequence its caller read")
	case !core.IsWriteID(input.WriteID):
		return core.Errorf(apicode.StatusWriteInput, "write_id must be a UUID: 36 characters, of version 1 to 8 and the RFC 9562 variant")
	}
	return nil
}

func (s *Server) createIssueStatusWrite(w http.ResponseWriter, r *http.Request) {
	if !s.RequireIssueV2(w, r, r.PathValue("key")) {
		return
	}
	body := core.V2Body[issueStatusWriteInput](r)
	if err := body.refusal(); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.answerIssueWrite(w, r, core.IssueWriteCall{
		Fields:  core.UpdateIssueInput{Status: body.Status, ExpectedSeq: body.ExpectedSeq, Actor: body.Actor},
		WriteID: body.WriteID,
	})
}
