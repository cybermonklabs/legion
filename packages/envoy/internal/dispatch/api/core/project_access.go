package core

import (
	"context"
	"errors"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (s *Server) AdminReaches(r *http.Request, viewer model.Viewer, key string) bool {
	caller, ownSignIn, ok := AdmittedCallerOf(r)
	if !ok {
		return false
	}
	return AdminReachesCaller(viewer, caller, ownSignIn, key, s.Deps.Admins)
}

// DeletionDay is the form in which a refusal says when a project was deleted.
const DeletionDay = "2 January 2006"

// ProjectDeletionText is what the read of one issue or artifact says about a deleted project.
const ProjectDeletionText = "project_deletion, {deleted_at, deleted_by}, is who deleted the project of this row and when, left out while the " +
	"project is not deleted and at a past cut. A deleted project's rows stay readable, and each write to one is 409 PROJECT_DELETED."

// LiveProject refuses a write to project key once a person has deleted the project.
func LiveProject(ctx context.Context, q Queryer, key string) error {
	return DeletedProjectRefusal(access.Live(ctx, q, key))
}

// DeletedProjectRefusal is err, or the refusal that names who deleted the project and when where err
// says that the project is deleted.
func DeletedProjectRefusal(err error) error {
	var deleted *access.DeletedError
	if !errors.As(err, &deleted) {
		return err
	}
	return Errorf(apicode.ProjectDeleted, "%s deleted %s on %s. Restore it to write here.",
		deleted.ByName, deleted.Key, deleted.Deletion.DeletedAt.UTC().Format(DeletionDay))
}
