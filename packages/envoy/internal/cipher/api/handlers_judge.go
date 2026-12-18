// handlers_judge.go: GET /v1/judge/held, POST /v1/judge/verdicts and GET /v1/judge/scopes, the
// routes cipher-judge, the model judge's own program, calls with its own ServiceAccount token as
// the caller judge (accountAuth), and the only routes the judgesRequests power reaches; the access
// review also reads GET /v1/judge/scopes (readsJudgeScopes), for cipher-judge replay. The judge
// reads the requests it holds and posts one verdict for each run; cipherd commits the verdict in
// the decision's own transaction and stays the only writer of grants. No answer holds a secret
// value.
package api

import (
	"errors"
	"log/slog"
	"net/http"

	"github.com/sjawhar/envoy/internal/cipher/answer"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/wire"
)

// judgeHeldResponse is GET /v1/judge/held's answer: wire.JudgeHeldResponse itself, named here
// because the broker's generated HTTP reference documents a route's answer from a type this
// package declares.
type judgeHeldResponse = wire.JudgeHeldResponse

// judgeVerdictBody is POST /v1/judge/verdicts's body: wire.JudgeVerdict itself, named here for
// the same reason.
type judgeVerdictBody = wire.JudgeVerdict

// judgeVerdictResponse is POST /v1/judge/verdicts's answer: wire.JudgeVerdictResponse itself,
// named here for the same reason.
type judgeVerdictResponse = wire.JudgeVerdictResponse

// judgeScopeResponse is GET /v1/judge/scopes's answer: wire.JudgeKey itself, named here for the
// same reason.
type judgeScopeResponse = wire.JudgeKey

// listJudgeHeld answers the requests the judge holds now (requests.Machine.JudgeHeld), one page
// of them: those past the record id ?after= names, the next_after of the page before, or with
// ?record= that one record, 404 JUDGE_NOT_HOLDING once the judge no longer holds it. An ?after=
// or a ?record= not of a record id's form is 400 RECORD_ID_INPUT.
func (s *server) listJudgeHeld(w http.ResponseWriter, r *http.Request, _ string) {
	query := r.URL.Query()
	after, recordID := query.Get("after"), query.Get("record")
	if (after != "" && !record.ValidID(after)) || (recordID != "" && !record.ValidID(recordID)) {
		writeError(w, http.StatusBadRequest, "RECORD_ID_INPUT", "after and record name record ids, which are lowercase-hex sha256 hashes")
		return
	}
	var held judgeHeldResponse
	var err error
	held, err = s.deps.Machine.JudgeHeld(r.Context(), after, recordID)
	switch {
	case errors.Is(err, requests.ErrJudgeHoldEnded):
		writeError(w, http.StatusNotFound, "JUDGE_NOT_HOLDING", "the model judge does not hold this record: it was decided, cancelled or expired, or its hold ended")
		return
	case err != nil:
		writeInternal(w, "read the judge's held requests", err)
		return
	}
	writeJSON(w, http.StatusOK, held)
}

// postJudgeVerdict commits one verdict of the judge's (requests.Machine.CommitVerdict) and answers
// what became of the request. A grant or a refusal of a scope that changed since the judge read
// it, by its digest or by the committed policy revision, is 409 SCOPE_CHANGED, and a grant whose
// reason names another issue than the request's signed reason is 409 VERDICT_ISSUE_MISMATCH; each
// handed the request to its person in the verdict's own transaction. A verdict for a record the
// judge does not hold is 409 JUDGE_NOT_HOLDING and writes nothing; one cipherd cannot read is 400
// VERDICT_INVALID. Each verdict writes one line, naming the caller, the record, the model and what
// became of it, or its refusal's code; the model's own words are in its request.judged row.
func (s *server) postJudgeVerdict(w http.ResponseWriter, r *http.Request, callerName string) {
	var body judgeVerdictBody
	if !readJSON(w, r, &body, "VERDICT_INVALID") {
		return
	}
	verdict, err := s.deps.Machine.CommitVerdict(r.Context(), body)
	// The record id and the model are the caller's words, of any length, so the line cuts them
	// (answer.ClipFields).
	line := answer.ClipFields([]any{"caller", callerName, "record", body.RecordID, "model", body.Model, "outcome", body.Outcome})
	switch {
	case errors.Is(err, requests.ErrVerdictInvalid):
		writeError(w, http.StatusBadRequest, "VERDICT_INVALID", err.Error())
		return
	case errors.Is(err, requests.ErrScopeChanged):
		slog.Info("broker judge: the verdict's scope changed, so the request went to its person", append(line, "code", "SCOPE_CHANGED")...)
		writeError(w, http.StatusConflict, "SCOPE_CHANGED", "the request's scope digest or the committed policy revision is not the one the judge read, so its verdict was not taken and the request went to its person")
		return
	case errors.Is(err, requests.ErrVerdictIssueMismatch):
		slog.Info("broker judge: the verdict's reason names another issue, so the request went to its person", append(line, "code", "VERDICT_ISSUE_MISMATCH")...)
		writeError(w, http.StatusConflict, "VERDICT_ISSUE_MISMATCH", "the verdict's reason names another issue than the request's signed reason, or none, so its grant was not taken and the request went to its person")
		return
	case errors.Is(err, requests.ErrJudgeHoldEnded):
		slog.Info("broker judge: the verdict names a record the judge does not hold, so nothing was written", append(line, "code", "JUDGE_NOT_HOLDING")...)
		writeError(w, http.StatusConflict, "JUDGE_NOT_HOLDING", "the model judge does not hold this record: it was decided, cancelled or expired, its hold ended, or a verdict on it already landed; nothing was written")
		return
	case err != nil:
		writeInternal(w, "commit the judge's verdict", err)
		return
	}
	slog.Info("broker judge: committed a verdict", append(line, "verdict", verdict)...)
	writeJSON(w, http.StatusOK, judgeVerdictResponse{Verdict: verdict})
}

// readJudgeScope answers one key's facts as the judge reads them (requests.Machine.JudgeScope):
// ?name= is required, 400 NAME_REQUIRED otherwise, and a name that is no key of tier judge is 404
// NO_JUDGE_SCOPE.
func (s *server) readJudgeScope(w http.ResponseWriter, r *http.Request, _ string) {
	name := r.URL.Query().Get("name")
	if name == "" {
		writeError(w, http.StatusBadRequest, "NAME_REQUIRED", "name is required: the key whose facts to read")
		return
	}
	var scope judgeScopeResponse
	var err error
	scope, err = s.deps.Machine.JudgeScope(r.Context(), name)
	switch {
	case errors.Is(err, requests.ErrNoJudgeScope):
		writeError(w, http.StatusNotFound, "NO_JUDGE_SCOPE", "the model judge decides no key of that name: it is not of tier judge")
		return
	case err != nil:
		writeInternal(w, "read the judge's scope", err)
		return
	}
	writeJSON(w, http.StatusOK, scope)
}
