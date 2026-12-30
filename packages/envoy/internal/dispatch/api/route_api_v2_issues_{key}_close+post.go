package api

import (
	"errors"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

const closeVerificationDescription = "Dispatch uses the live Verification checks for an issue with no parent in its project when the project gates no step. " +
	"Other issues use the standing approved Verification version, including after a newer draft. If approval is required and no version is approved, no checks count. "

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/issues/{key}/close", Caller: core.CallerRule{Kind: core.CallerIssueCloserForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightPathForAPI, Scope: core.ScopeProjectForAPI, ProjectOf: core.ProjectPathIssueForAPI,
		Description: "Close the issue with {request_id, expected_revision, reason?}. The request_id is a UUID and expected_revision " +
			"is the issue's last_seq. A person or the issue's proven project daemon may request verified close without a reason. " +
			"Only the current managing parent's proven architect may supply a nonblank reason to cancel unfinished work. An unauthorized caller " +
			"gets 403 CLOSE_CALLER_FORBIDDEN. An invalid UUID, missing or negative revision, or blank reason gives 400 CLOSE_INPUT. " +
			"Dispatch stores request IDs in lowercase. A repeat returns the first close record, and to a personal token its reason names only what that token may read. Changing the actor, revision, or reason " +
			"of an existing request gives 409 CLOSE_REQUEST_REUSED. " +
			closeVerificationDescription +
			"Dispatch computes the standing check verdicts before taking the issue's lock and compares their inputs under the lock. Repeated changes give 503 ISSUE_CHECKS_CHANGED. " +
			"Named blockers and reasoned cancellation use stored pull requests and live check answers before stored-proof fills. " +
			"A successful mutable GitHub answer absent from storage needs a fill only when storage and the established request-only inputs do not pass every check. " +
			"The same request's fixed-commit ancestry answer may confirm without a stored row; a stored ancestry answer takes precedence, and a changed or vanished observed row makes that attempt stale. " +
			"A needed answer affecting a stored closed pull request uses the ordinary eventful writer before the close transaction. " +
			"The caller's expected_revision is unchanged, so events that move it give CLOSE_REVISION_STALE. " +
			"When a refusal uses a stored open pull request whose fetched state or credit changed, Dispatch marks the pull request to be read from GitHub again while the row remains open and credited to this issue. " +
			"That mark changes no credit or issue revision and creates no event. The scheduled refresh applies the answer with its ordinary events. " +
			"Under the lock, Dispatch answers already_closed for a done issue, then checks the rules in order. " +
			"A changed revision gives CLOSE_REVISION_STALE. An open child gives CLOSE_CHILD_OPEN. An open attributed pull request " +
			"gives CLOSE_PULL_REQUEST_OPEN. A non-cancelled task that merges separately gives CLOSE_DELIVERY_MISSING until it " +
			"delivers, and the refusal names the undelivered task IDs. A task merges separately when merges is true. If merges " +
			"is omitted, a task that produces work merges separately when no other task that produces work lists it in needs. " +
			"A task with merges set to false does not merge separately. Delivery requires a merge commit into the repository's " +
			"recorded default branch. " +
			"Without a qualifying merge, document-only work needs at least one eligible check. " +
			"A check with a standing failure gives CLOSE_CHECK_FAILED. A check with no standing pass gives " +
			"CLOSE_CHECK_PENDING. Where the workflow holds a generated production check for a delivered merge (task key " +
			"generated/production/{generation}/{task key}), that check's attempt must take the merge's attempt as input and report " +
			"the merge commit, and its pass must stand: a failure gives CLOSE_CHECK_FAILED and anything else CLOSE_CHECK_PENDING, " +
			"whatever the other checks say, until a later attempt of that check passes or its slot is cancelled. " +
			"A defect gives CLOSE_DEFECT_OPEN until at least one task names it and every such task is delivered " +
			"or cancelled with a recorded reason. An ask that is still open gives CLOSE_ASK_OPEN. " +
			"A reason from the current managing parent permits cancellation when verification finds unfinished work and no child is open. " +
			"Dispatch records the reason on the close request and appends issue.closed with close {disposition: cancelled, request_id, actor}. " +
			"A verified close instead records disposition verified. The event and record commit in one transaction. " +
			"The close record gives 200 for closed or already_closed, and 409 with error for a close refusal. " +
			"The refusal names only issues the caller may read and counts the rest. A refusal from the shared PATCH status " +
			"write is returned without a close record.",
		Handler: (&server{Server: s}).closeIssue, Resource: "close", Kind: core.KindSingletonForAPI, Key: "{key}",
		Body: core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: core.IssueCloseInput{}},
		Shape: core.RouteShape{
			Status: http.StatusOK, Response: core.IssueCloseRecord{},
			Refusals: []core.RouteAnswer{
				{Status: http.StatusConflict, Body: issueCloseRefusalBody{}},
				{Status: http.StatusConflict, Body: core.ParentStatusConflictBody{}},
			},
		},
		NoRequestKey: true, NoCommand: "program-only:verified-close",
		Refusals: core.DocumentRefusals(
			core.UndeclaredKeyRefusal, core.ActingSessionMismatchRefusal, core.IssueMissingRefusal, closeInputRefusal, closeCallerRefusal, closeRequestRefusal,
			closeRevisionRefusal, closeChildRefusal, closePullRequestRefusal, closeDeliveryRefusal, closeCheckFailedRefusal,
			closeCheckPendingRefusal, closeDefectRefusal, closeAskRefusal, parentStatusConflictRefusal,
			apicode.Refusal{Condition: apicode.StatusWriterNotPermitted, Code: apicode.StatusWriteNotPermitted},
			apicode.Refusal{Condition: apicode.ParentLockContended, Code: apicode.ParentContended},
			apicode.Refusal{Condition: apicode.IssueCloseChecksChanged, Code: apicode.IssueChecksChanged},
		),
	}
})

func (s *server) closeIssue(w http.ResponseWriter, r *http.Request) {
	admission := r.Context().Value(core.AdmittedIssueCloseKey{}).(core.AdmittedIssueClose)
	ctx, key := r.Context(), r.PathValue("key")
	request := admission.Request
	if request == nil {
		request = s.PrepareIssueClose(w, r, key, core.V2Body[core.IssueCloseInput](r), admission.Writer)
		if request == nil {
			return
		}
	}
	if request.Record != nil {
		s.writeCloseRecord(w, r, *request.Record)
		return
	}
	inclusions, err := s.readCloseMergeInclusions(ctx, key, request.Expected)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	request.Inclusions = inclusions
	done := "done"
	if _, err := s.WriteIssue(ctx, core.IssueWriteCall{
		Writer: admission.Writer, Key: key, Fields: core.UpdateIssueInput{Status: &done},
		Outliving: core.OutlivingTheClient(r), AdviceRoute: core.RouteName(ctx), Close: request,
	}); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if request.Record == nil {
		s.WriteHandlerError(w, r, errors.New("the close wrote no record of its request"))
		return
	}
	s.writeCloseRecord(w, r, *request.Record)
}
