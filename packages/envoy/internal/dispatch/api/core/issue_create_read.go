package core

import (
	"context"
	"encoding/json"

	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func RequireCreateProject(ctx context.Context, q Queryer, caller model.Actor, tie ProjectTie, project string) error {
	viewer, carried := ViewerFrom(ctx)
	if !carried {
		var err error
		if viewer, err = access.Resolve(ctx, q, caller); err != nil {
			return err
		}
	}
	if tie.Tied() {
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
func (s *Server) AuthorizeStoredIssue(w http.ResponseWriter, r *http.Request, stored []byte) bool {
	var issue struct {
		Project string `json:"project"`
	}
	caller, _, admitted := AdmittedCallerOf(r)
	tie, err := s.CallerProject(r)
	switch {
	case err != nil:
	case !admitted:
		err = ErrNoAdmittedCaller
	default:
		if err = json.Unmarshal(stored, &issue); err == nil {
			err = RequireCreateProject(r.Context(), s.Database(), caller, tie, issue.Project)
		}
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return false
	}
	return true
}
