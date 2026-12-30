package core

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
		held, err := ReadTaskPlanHolder(ctx, tx, issue)
		if err != nil || !held.Recorded || held.TeamIssue == locked {
			return elsewhere, err
		}
		if err := store.LockOwners(ctx, tx, store.IssueOwner(issue), store.IssueOwner(held.TeamIssue)); err != nil {
			return false, err
		}
		locked = held.TeamIssue
	}
}

// LockSuggestionPlanHolder takes the owner lock of the issue whose team holds the plan that
// comment's suggestion changes. A write that decides or deletes the suggestion takes it in the
// opening of its transaction, because RequirePlanDocumentWrite asks for it after that.
func LockSuggestionPlanHolder(ctx context.Context, tx pgx.Tx, comment model.Comment) error {
	if comment.Suggestion == nil || comment.Anchor == nil {
		return nil
	}
	artifact, err := LoadArtifactRowByID(ctx, tx, comment.Anchor.ArtifactID)
	if IsArtifactNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	managed, err := ManagedPlanDocument(ctx, tx, artifact)
	if err != nil || !managed {
		return err
	}
	_, err = lockPlanHolder(ctx, tx, *artifact.IssueKey)
	return err
}

func ManagedPlanDocument(ctx context.Context, q store.Queryer, artifact model.Artifact) (bool, error) {
	if artifact.IssueKey == nil || artifact.Kind != "doc" {
		return false, nil
	}
	issue := *artifact.IssueKey
	managed, err := TaskPlanHasCustody(ctx, q, issue)
	if err != nil || !managed {
		return false, err
	}
	if DocumentPlays(artifact, model.ArtifactRolePlan) {
		return true, nil
	}
	plan, err := workflowstore.NewestPlan(ctx, q, issue)
	if err != nil {
		return false, err
	}
	return plan != nil && plan.Document != nil && plan.Document.ArtifactID == artifact.ID, nil
}

func PlanDocumentWriteRefusal(ctx context.Context, q Queryer, writer IssueWriter, artifact model.Artifact) (managed bool, err error) {
	if managed, err = ManagedPlanDocument(ctx, q, artifact); err != nil || !managed {
		return false, err
	}
	return true, requireTaskPlanWrite(ctx, q, writer, *artifact.IssueKey, artifact.Project, "")
}

func (s *Server) RequirePlanDocumentWrite(r *http.Request, tx pgx.Tx, artifact model.Artifact, author model.Actor) error {
	ctx := r.Context()
	caller, _, ok := AdmittedCallerOf(r)
	if !ok {
		return ErrNoAdmittedCaller
	}
	project, _, err := s.CallerProject(r)
	if err != nil {
		return err
	}
	writer := IssueWriter{Actor: author, Caller: caller, Credential: caller.Credential, CallerProject: project}
	managed, err := PlanDocumentWriteRefusal(ctx, tx, writer, artifact)
	if !managed {
		return err
	}
	issue := *artifact.IssueKey
	if err == nil {
		elsewhere, lockErr := lockPlanHolder(ctx, tx, issue)
		if lockErr != nil {
			return lockErr
		}
		if elsewhere {
			err = requireTaskPlanWrite(ctx, tx, writer, issue, artifact.Project, "")
		}
	}
	var refusal *apicode.Refused
	if RequestAPIVersion(r) == ApiV1 && errors.As(err, &refusal) {
		switch refusal.Code {
		case apicode.RunReportForbidden:
			return Errorf(apicode.RoleHolderForbidden, "%s", refusal.Message)
		case apicode.RunReportConflict:
			return Errorf(apicode.StateStale, "%s", refusal.Message)
		}
	}
	return err
}
