package api

import (
	"errors"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

const closeVerificationDescription = "Dispatch uses the live Verification checks for an issue with no parent in its project when the project gates no step. " +
	"Other issues use the standing approved Verification version, including after a newer draft. If approval is required and no version is approved, no checks count. "

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/issues/{key}/close", Caller: callerRule{Kind: callerIssueCloser}, Versions: onlyV2,
		Sight: sightPath, Scope: scopeProject, ProjectOf: projectPathIssue,
		Description: "Close the issue with {request_id, expected_revision, reason?}. The request_id is a UUID and expected_revision " +
			"is the issue's last_seq. A person or the issue's proven project daemon may request verified close without a reason. " +
			"Only the current managing parent's proven architect may supply a nonblank reason to cancel unfinished work. An unauthorized caller " +
			"gets 403 CLOSE_CALLER_FORBIDDEN. An invalid UUID, missing or negative revision, or blank reason gives 400 CLOSE_INPUT. " +
			"Dispatch stores request IDs in lowercase. A repeat returns the first close record. Changing the actor, revision, or reason " +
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
		Handler: s.closeIssue, Resource: "close", Kind: kindSingleton, Key: "{key}",
		Body: requestBody{Kind: bodyJSON, Type: issueCloseInput{}},
		Shape: routeShape{
			Status: http.StatusOK, Response: issueCloseRecord{},
			Refusals: []routeAnswer{
				{Status: http.StatusConflict, Body: issueCloseRefusalBody{}},
				{Status: http.StatusConflict, Body: parentStatusConflictBody{}},
			},
		},
		NoRequestKey: true, NoCommand: "program-only:verified-close",
		Refusals: documentRefusals(
			undeclaredKeyRefusal, issueMissingRefusal, closeInputRefusal, closeCallerRefusal, closeRequestRefusal,
			closeRevisionRefusal, closeChildRefusal, closePullRequestRefusal, closeDeliveryRefusal, closeCheckFailedRefusal,
			closeCheckPendingRefusal, closeDefectRefusal, closeAskRefusal, parentStatusConflictRefusal,
			apicode.Refusal{Condition: apicode.StatusWriterNotPermitted, Code: apicode.StatusWriteNotPermitted},
			apicode.Refusal{Condition: apicode.ParentLockContended, Code: apicode.ParentContended},
			apicode.Refusal{Condition: apicode.IssueCloseChecksChanged, Code: apicode.IssueChecksChanged},
		),
	}
})

type admittedIssueCloseKey struct{}

type admittedIssueClose struct {
	writer  issueWriter
	request *issueCloseRequest
}

func (s *server) prepareIssueClose(w http.ResponseWriter, r *http.Request, key string, input issueCloseInput, writer issueWriter) *issueCloseRequest {
	ctx := r.Context()
	if hidesIssue(ctx, key) {
		writeError(w, r, apicode.IssueNotFound, "issue not found")
		return nil
	}
	pool, err := s.readyPool()
	if err != nil {
		s.writeHandlerError(w, r, err)
		return nil
	}
	var project string
	var parent *string
	if err := pool.QueryRow(ctx, `select project_key, parent_key from issues where key = $1`, key).Scan(&project, &parent); errors.Is(err, pgx.ErrNoRows) {
		writeError(w, r, apicode.IssueNotFound, "issue not found")
		return nil
	} else if err != nil {
		s.writeHandlerError(w, r, err)
		return nil
	}
	if !isWriteID(input.RequestID) {
		writeError(w, r, apicode.CloseInput, "request_id must be a UUID: 36 characters, of version 1 to 8 and the RFC 9562 variant")
		return nil
	}
	if input.ExpectedRevision == nil || *input.ExpectedRevision < 0 {
		writeError(w, r, apicode.CloseInput, "expected_revision is required: the issue's revision (its last_seq) the caller read, zero or more")
		return nil
	}
	request := &issueCloseRequest{requestID: strings.ToLower(input.RequestID), expected: *input.ExpectedRevision,
		actor: closeActorOf(writer.actor), sees: closeSight(ctx)}
	if input.Reason != nil {
		request.reason = *input.Reason
		if strings.TrimSpace(request.reason) == "" || strings.ContainsRune(request.reason, 0) {
			writeError(w, r, apicode.CloseInput, "reason must contain text without a NUL character")
			return nil
		}
	}
	request.parentOnly = request.reason != "" || (!writer.provesProjectDaemon(project) && !writer.credential.IsPerson())
	held, found, err := readCloseRecord(ctx, pool, key, request.requestID)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return nil
	}
	if err := request.authorize(ctx, pool, writer, key, project, parent, held, found); err != nil {
		s.writeHandlerError(w, r, err)
		return nil
	}
	if found {
		if err := request.refuseChangedRequest(held); err != nil {
			s.writeHandlerError(w, r, err)
			return nil
		}
		request.record = &held
	}
	return request
}

func (s *server) closeIssue(w http.ResponseWriter, r *http.Request) {
	admission := r.Context().Value(admittedIssueCloseKey{}).(admittedIssueClose)
	ctx, key := r.Context(), r.PathValue("key")
	request := admission.request
	if request == nil {
		request = s.prepareIssueClose(w, r, key, v2Body[issueCloseInput](r), admission.writer)
		if request == nil {
			return
		}
	}
	if request.record != nil {
		s.writeCloseRecord(w, *request.record)
		return
	}
	inclusions, err := s.readCloseMergeInclusions(ctx, key, request.expected)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	request.inclusions = inclusions
	done := "done"
	if _, err := s.writeIssue(ctx, issueWriteCall{
		writer: admission.writer, key: key, fields: updateIssueInput{Status: &done},
		outliving: outlivingTheClient(r), adviceRoute: routeName(ctx), close: request,
	}); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if request.record == nil {
		s.writeHandlerError(w, r, errors.New("the close wrote no record of its request"))
		return
	}
	s.writeCloseRecord(w, *request.record)
}
