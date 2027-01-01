package core

import (
	"errors"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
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
	if !IsWriteID(input.RequestID) {
		WriteError(w, r, apicode.CloseInput, "request_id must be a UUID: 36 characters, of version 1 to 8 and the RFC 9562 variant")
		return nil
	}
	if input.ExpectedRevision == nil || *input.ExpectedRevision < 0 {
		WriteError(w, r, apicode.CloseInput, "expected_revision is required: the issue's revision (its last_seq) the caller read, zero or more")
		return nil
	}
	request := &issueCloseRequest{requestID: strings.ToLower(input.RequestID), Expected: *input.ExpectedRevision,
		actor: closeActorOf(writer.Actor), sees: CloseSight(ctx),
		byToken: writer.Credential != nil && writer.Credential.TokenID != ""}
	if input.Reason != nil {
		request.reason = *input.Reason
		if strings.TrimSpace(request.reason) == "" || strings.ContainsRune(request.reason, 0) {
			WriteError(w, r, apicode.CloseInput, "reason must contain text without a NUL character")
			return nil
		}
	}
	request.parentOnly = !writer.Credential.IsPerson() && (request.reason != "" || !writer.ProvesProjectDaemon(project))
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
		request.RepeatsCheckRefusal = held.refusedForChecks()
		if request.RepeatsCheckRefusal {
			request.revision = &delivery.IssueRevision{Issue: key, At: held.Revision}
		} else {
			request.Record = &held
		}
	}
	return request
}
