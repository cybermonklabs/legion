package api

import (
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/issues/{key}/close", Auth: authAny, Versions: onlyV2,
		Sight: sightPath, Scope: scopeProject, ProjectOf: projectPathIssue,
		Description: "Close the issue (status done) on Dispatch's own verified basis. The body is {request_id, expected_revision}: " +
			"request_id is a UUID of the caller's own, and expected_revision is the issue's revision (its last_seq) the caller read. " +
			"Only the issue's proven project daemon or a person may call it; any other caller is 403 CLOSE_CALLER_FORBIDDEN, " +
			"and a body without a UUID request_id or an expected_revision of zero or more is 400 CLOSE_INPUT. " +
			"Dispatch records the answer of each request_id, and a repeat of the id is answered that record and writes nothing, " +
			"whatever the issue's state now; a repeat that names another expected_revision or actor is 409 CLOSE_REQUEST_REUSED " +
			"and records nothing. Otherwise Dispatch judges, under the issue's lock and in this order: an issue already done is " +
			"answered outcome already_closed; an expected_revision that is not the issue's revision is refused CLOSE_REVISION_STALE; " +
			"a child that is not done CLOSE_CHILD_OPEN; an attributed pull request still open CLOSE_PULL_REQUEST_OPEN; no attributed " +
			"pull request merged into its repository's default branch with a merge commit, an attributed merge into another branch, " +
			"or no approved check to deliver document-only work, CLOSE_DELIVERY_MISSING; a current check (as GET " +
			"/api/v1/issues/{key}/results answers its pass_stands) whose fail stands CLOSE_CHECK_FAILED, and one with no standing pass " +
			"CLOSE_CHECK_PENDING; an open defect CLOSE_DEFECT_OPEN; an ask neither answered nor resolved CLOSE_ASK_OPEN. " +
			"Otherwise Dispatch writes status done as PATCH /api/v2/issues/{key} writes it, with the caller as actor and its " +
			"issue.closed marked close {disposition: verified, request_id, actor}, in the transaction that records the answer, " +
			"outcome closed. The answer is the record {issue, request_id, expected_revision, actor, outcome, code, reason, revision, " +
			"answered_at}: 200 for closed and already_closed, and 409 for refused, with error beside it. reason names only the issues " +
			"the caller may read, and counts the rest. The PATCH's own refusals of a close still apply.",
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
		),
	}
})

func (s *server) closeIssue(w http.ResponseWriter, r *http.Request) {
	writer, err := s.requestWriter(r, nil)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	ctx, key := r.Context(), r.PathValue("key")
	if hidesIssue(ctx, key) {
		writeError(w, r, apicode.IssueNotFound, "issue not found")
		return
	}
	pool, err := s.readyPool()
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	var project string
	if err := pool.QueryRow(ctx, `select project_key from issues where key = $1`, key).Scan(&project); errors.Is(err, pgx.ErrNoRows) {
		writeError(w, r, apicode.IssueNotFound, "issue not found")
		return
	} else if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if !writer.provesProjectDaemon(project) && !writer.credential.IsPerson() {
		writeError(w, r, apicode.CloseCallerForbidden,
			"only the issue's proven project daemon or a person can close an issue on Dispatch's verified basis")
		return
	}
	input := v2Body[issueCloseInput](r)
	if !isWriteID(input.RequestID) {
		writeError(w, r, apicode.CloseInput, "request_id must be a UUID: 36 characters, of version 1 to 8 and the RFC 9562 variant")
		return
	}
	if input.ExpectedRevision == nil || *input.ExpectedRevision < 0 {
		writeError(w, r, apicode.CloseInput, "expected_revision is required: the issue's revision (its last_seq) the caller read, zero or more")
		return
	}
	actor := closeActorOf(writer.actor)
	if held, found, err := readCloseRecord(ctx, pool, key, input.RequestID); err != nil {
		s.writeHandlerError(w, r, err)
		return
	} else if found {
		if err := refuseChangedCloseRequest(held, *input.ExpectedRevision, actor); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		s.writeCloseRecord(w, r, held)
		return
	}
	checks, _, err := s.readIssueChecks(ctx, key, "", nil, nil, nil)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	request := &issueCloseRequest{requestID: input.RequestID, expected: *input.ExpectedRevision, actor: actor, checks: checks.Checks,
		sees: closeSight(ctx)}
	done := "done"
	if _, err := s.writeIssue(ctx, issueWriteCall{
		writer: writer, key: key, fields: updateIssueInput{Status: &done},
		outliving: outlivingTheClient(r), adviceRoute: routeName(ctx), close: request,
	}); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if request.record == nil {
		s.writeHandlerError(w, r, errors.New("the verified close wrote no record of its request"))
		return
	}
	s.writeCloseRecord(w, r, *request.record)
}
