package documentkit

import (
	"context"
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func LockPlanHolder(ctx context.Context, tx pgx.Tx, issue string) (elsewhere bool, err error) {
	for locked := issue; ; elsewhere = true {
		held, err := core.ReadTaskPlanHolder(ctx, tx, issue)
		if err != nil || !held.Recorded || held.TeamIssue == locked {
			return elsewhere, err
		}
		if err := store.LockOwners(ctx, tx, store.IssueOwner(issue), store.IssueOwner(held.TeamIssue)); err != nil {
			return false, err
		}
		locked = held.TeamIssue
	}
}

func ManagedPlanDocument(ctx context.Context, q store.Queryer, artifact model.Artifact) (bool, error) {
	if artifact.IssueKey == nil || artifact.Kind != "doc" {
		return false, nil
	}
	issue := *artifact.IssueKey
	managed, err := core.TaskPlanHasCustody(ctx, q, issue)
	if err != nil || !managed {
		return false, err
	}
	if core.DocumentPlays(artifact, model.ArtifactRolePlan) {
		return true, nil
	}
	plan, err := workflowstore.NewestPlan(ctx, q, issue)
	if err != nil {
		return false, err
	}
	return plan != nil && plan.Document != nil && plan.Document.ArtifactID == artifact.ID, nil
}

func PlanDocumentWriteRefusal(ctx context.Context, q core.Queryer, writer core.IssueWriter, artifact model.Artifact) (managed bool, err error) {
	if managed, err = ManagedPlanDocument(ctx, q, artifact); err != nil || !managed {
		return false, err
	}
	return true, requireTaskPlanWrite(ctx, q, writer, *artifact.IssueKey, artifact.Project, "")
}

func (s *Server) RequirePlanDocumentWrite(r *http.Request, tx pgx.Tx, artifact model.Artifact, author model.Actor) error {
	ctx := r.Context()
	caller, _, ok := core.AdmittedCallerOf(r)
	if !ok {
		return core.ErrNoAdmittedCaller
	}
	writer, err := s.IssueWriterAs(r, caller, author)
	if err != nil {
		return err
	}
	managed, err := PlanDocumentWriteRefusal(ctx, tx, writer, artifact)
	if !managed {
		return err
	}
	issue := *artifact.IssueKey
	if err == nil {
		elsewhere, lockErr := LockPlanHolder(ctx, tx, issue)
		if lockErr != nil {
			return lockErr
		}
		if elsewhere {
			err = requireTaskPlanWrite(ctx, tx, writer, issue, artifact.Project, "")
		}
	}
	var refusal *apicode.Refused
	if core.RequestAPIVersion(r) == core.ApiV1 && errors.As(err, &refusal) {
		switch refusal.Code {
		case apicode.RunReportForbidden:
			return core.Errorf(apicode.RoleHolderForbidden, "%s", refusal.Message)
		case apicode.RunReportConflict:
			return core.Errorf(apicode.StateStale, "%s", refusal.Message)
		}
	}
	return err
}
