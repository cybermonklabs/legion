package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func lockPlanHolder(ctx context.Context, tx pgx.Tx, issue string) (elsewhere bool, err error) {
	for locked := issue; ; elsewhere = true {
		held, err := readTaskPlanHolder(ctx, tx, issue)
		if err != nil || !held.Recorded || held.TeamIssue == locked {
			return elsewhere, err
		}
		if err := store.LockOwners(ctx, tx, store.IssueOwner(issue), store.IssueOwner(held.TeamIssue)); err != nil {
			return false, err
		}
		locked = held.TeamIssue
	}
}

func lockSuggestionPlanHolder(ctx context.Context, tx pgx.Tx, comment model.Comment) error {
	if comment.Suggestion == nil || comment.Anchor == nil {
		return nil
	}
	artifact, err := loadArtifactRowByID(ctx, tx, comment.Anchor.ArtifactID)
	if isArtifactNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	managed, err := managedPlanDocument(ctx, tx, artifact)
	if err != nil || !managed {
		return err
	}
	_, err = lockPlanHolder(ctx, tx, *artifact.IssueKey)
	return err
}

func managedPlanDocument(ctx context.Context, q store.Queryer, artifact model.Artifact) (bool, error) {
	if artifact.IssueKey == nil || artifact.Kind != "doc" {
		return false, nil
	}
	issue := *artifact.IssueKey
	managed, err := taskPlanHasCustody(ctx, q, issue)
	if err != nil || !managed {
		return false, err
	}
	if documentPlays(artifact, model.ArtifactRolePlan) {
		return true, nil
	}
	plan, err := workflowstore.NewestPlan(ctx, q, issue)
	if err != nil {
		return false, err
	}
	return plan != nil && plan.Document != nil && plan.Document.ArtifactID == artifact.ID, nil
}

func (s *server) requirePlanDocumentWrite(r *http.Request, tx pgx.Tx, artifact model.Artifact, author model.Actor) error {
	ctx := r.Context()
	protected, err := managedPlanDocument(ctx, tx, artifact)
	if err != nil || !protected {
		return err
	}
	caller, _, ok := admittedCallerOf(r)
	if !ok {
		return errNoAdmittedCaller
	}
	project, _, err := s.callerProject(r)
	if err != nil {
		return err
	}
	writer := issueWriter{actor: author, caller: caller, credential: caller.Credential, callerProject: project}
	issue := *artifact.IssueKey
	err = requireTaskPlanWrite(ctx, tx, writer, issue, artifact.Project, "")
	if err == nil {
		elsewhere, lockErr := lockPlanHolder(ctx, tx, issue)
		if lockErr != nil {
			return lockErr
		}
		if elsewhere {
			err = requireTaskPlanWrite(ctx, tx, writer, issue, artifact.Project, "")
		}
	}
	var refusal *apiError
	if requestAPIVersion(r) == apiV1 && errors.As(err, &refusal) {
		switch refusal.code {
		case apicode.RunReportForbidden:
			return errorf(apicode.RoleHolderForbidden, "%s", refusal.message)
		case apicode.RunReportConflict:
			return errorf(apicode.StateStale, "%s", refusal.message)
		}
	}
	return err
}
