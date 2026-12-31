package core

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

type AdmittedIssueCloseKey struct{}

type AdmittedIssueClose struct {
	Writer  IssueWriter        `json:"-" dispatch:"private"`
	Request *issueCloseRequest `json:"-" dispatch:"private"`
}

func (s *Server) PrepareIssueClose(w http.ResponseWriter, r *http.Request, key string, input IssueCloseInput, writer IssueWriter) *issueCloseRequest {
	ctx := r.Context()
	if access.HidesIssue(ctx, key) {
		WriteError(w, r, apicode.IssueNotFound, "issue not found")
		return nil
	}
	pool, err := s.ReadyPool()
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return nil
	}
	var project string
	var parent *string
	if err := pool.QueryRow(ctx, `select project_key, parent_key from issues where key = $1`, key).Scan(&project, &parent); errors.Is(err, pgx.ErrNoRows) {
		WriteError(w, r, apicode.IssueNotFound, "issue not found")
		return nil
	} else if err != nil {
		s.WriteHandlerError(w, r, err)
		return nil
	}
	if err := closeInputProblem(input); err != nil {
		s.WriteHandlerError(w, r, err)
		return nil
	}
	request := newIssueCloseRequest(ctx, input, writer, project)
	held, found, err := request.readHeld(ctx, pool, key)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return nil
	}
	if err := request.authorize(ctx, pool, writer, key, project, parent, held, found); err != nil {
		s.WriteHandlerError(w, r, err)
		return nil
	}
	if found {
		if err := request.refuseChangedRequest(held); err != nil {
			s.WriteHandlerError(w, r, err)
			return nil
		}
		request.Record = &held
	}
	return request
}

func closeInputProblem(input IssueCloseInput) error {
	if !IsWriteID(input.RequestID) {
		return InputErrorf("request_id", apicode.CloseInput, "request_id must be a UUID: 36 characters, of version 1 to 8 and the RFC 9562 variant")
	}
	if input.ExpectedRevision == nil || *input.ExpectedRevision < 0 {
		return InputErrorf("expected_revision", apicode.CloseInput, "expected_revision is required: the issue's revision (its last_seq) the caller read, zero or more")
	}
	if input.Reason != nil && (strings.TrimSpace(*input.Reason) == "" || strings.ContainsRune(*input.Reason, 0)) {
		return InputErrorf("reason", apicode.CloseInput, "reason must contain text without a NUL character")
	}
	return nil
}

func newIssueCloseRequest(ctx context.Context, input IssueCloseInput, writer IssueWriter, project string) *issueCloseRequest {
	request := &issueCloseRequest{requestID: strings.ToLower(input.RequestID), Expected: *input.ExpectedRevision,
		actor: closeActorOf(writer.Actor), sees: CloseSight(ctx),
		byToken: writer.Credential != nil && writer.Credential.TokenID != ""}
	if input.Reason != nil {
		request.reason = *input.Reason
	}
	request.parentOnly = request.reason != "" || (!writer.ProvesProjectDaemon(project) && !writer.Credential.IsPerson())
	return request
}

func issueCloserAdmits(person bool, writer IssueWriter, project string, reason *string) bool {
	return person || writer.ProvesProjectDaemon(project) || reason != nil && provesManagingCloseSession(writer, project)
}

// IssueCloserRefuses is whether the issue closer's gate (gateIssueCloser) refuses caller and the
// close it sends to the issue key.
func IssueCloserRefuses(caller RuleCaller, key string, input IssueCloseInput) bool {
	person := caller.Credential.IsPerson()
	return !person && !CredentialProvesSession(caller.Actor) ||
		!issueCloserAdmits(person, caller.Writing(caller.Actor.Recorded()), LegionProjectOf(key), input.Reason)
}
