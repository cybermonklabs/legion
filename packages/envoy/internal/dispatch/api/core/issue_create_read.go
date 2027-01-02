package core

import (
	"context"
	"encoding/json"

	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
)

func RequireCreateProject(ctx context.Context, q Queryer, caller IssueWriter, project string) error {
	viewer, carried := ViewerFrom(ctx)
	if !carried {
		var err error
		if viewer, err = access.Resolve(ctx, q, caller.Caller); err != nil {
			return err
		}
	}
	if tie := caller.CallerProject; tie.Tied() {
		private, found, err := ProjectVisibility(ctx, q, project)
		if err != nil {
			return err
		}
		if !found || !access.CredentialCovers(tie.Credential(viewer, caller.Credential), project, private) {
			return pgx.ErrNoRows
		}
	}
	if !access.SeesEveryRow(viewer) && !slices.Contains(viewer.Sees, project) {
		return pgx.ErrNoRows
	}
	return nil
}

// AuthorizeStoredIssue holds the replay of a create to the project of the issue it answers, as the
// create itself is held. The answer is kept under the caller's login, which outlives what its
// credential reaches.
func (s *Server) AuthorizeStoredIssue(w http.ResponseWriter, r *http.Request, stored []byte) ([]byte, bool) {
	caller, _, _ := AdmittedCallerOf(r)
	writer, err := s.IssueWriterAs(r, caller, caller)
	if err == nil {
		err = s.AdmitStoredIssue(r.Context(), writer, stored)
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return nil, false
	}
	return stored, true
}

// AdmitStoredIssue is the check of AuthorizeStoredIssue alone: writer is the request's caller, and stored
// the create's kept answer.
func (s *Server) AdmitStoredIssue(ctx context.Context, writer IssueWriter, stored []byte) error {
	var issue struct {
		Project string `json:"project"`
	}
	if err := json.Unmarshal(stored, &issue); err != nil {
		return err
	}
	return RequireCreateProject(ctx, s.Database(), writer, issue.Project)
}
