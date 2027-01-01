package core

import (
	"context"
	"net/http"

	"github.com/jackc/pgx/v5"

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
	writer, err := s.issueWriterAs(r, caller, author)
	if err != nil {
		return err
	}
	managed, err := PlanDocumentWriteRefusal(ctx, tx, writer, artifact)
	if err != nil || !managed {
		return err
	}
	issue := *artifact.IssueKey
	elsewhere, err := lockPlanHolder(ctx, tx, issue)
	if err != nil || !elsewhere {
		return err
	}
	return requireTaskPlanWrite(ctx, tx, writer, issue, artifact.Project, "")
}

// PlanDocumentWriteText says, for a v1 route description, which writer RequirePlanDocumentWrite
// admits to a managed plan document, then PlanDocumentChecksText. ManagedPlanDocument manages a
// document once a take of the issue's plan task has stored the task's slot, and DocumentPlays also
// counts a document with no role under the plan role's slug. write names the route's write, such
// as "An edit of", and opens the text.
func PlanDocumentWriteText(write string) string {
	return write + " the plan document of an issue whose plan task has been taken needs the plan holder's current architect, " +
		"on its own proven session in the holding team's project. The plan document is the document in the plan role, " +
		"a document that is not retired, has no role and has the slug " + model.RoleDocumentSlugs[model.ArtifactRolePlan] +
		", or the document of the issue's newest plan. " + PlanDocumentChecksText
}

// PlanDocumentChecksText gives, in RequireTaskPlanSelection's order, the codes a v1 write to a
// managed plan document gets.
const PlanDocumentChecksText = "After checking project scope, Dispatch checks plan authority as follows. " +
	"A plan task with no current holder is 409 STATE_STALE. An inactive holding issue, or a team run of another issue " +
	"that no longer holds a current grant for the plan task of its own issue, is 403 ROLE_HOLDER_FORBIDDEN. A holding " +
	"issue with no proven current architect is also 403 ROLE_HOLDER_FORBIDDEN. After those checks pass, a team grant " +
	"at another attempt than the one the plan task's grant recorded is 409 STATE_STALE. Last, a writer other than " +
	"that architect is 403 ROLE_HOLDER_FORBIDDEN."
