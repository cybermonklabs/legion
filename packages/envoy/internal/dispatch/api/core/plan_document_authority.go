package core

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// planHolderIssueLockWait bounds how long a write to a plan document waits for the owner lock of
// the plan holder's issue, which another request holds for a moment, as the daemon's launch
// confirmation of the holder's planner does. The write already holds the lock of the document's
// issue, and a request that locks both issues in one call (taskTakeOwners) takes them in
// owner_lock's hash order, which can put the holder's issue first. The bound is below Postgres's
// one-second deadlock_timeout, so in that cycle this write gives up first, with a refusal that a
// retry answers, and the other request goes on.
const planHolderIssueLockWait = 500 * time.Millisecond

// boundPlanHolderLockWait sets the transaction's lock_timeout to $1 milliseconds, unless the bound
// in force is shorter, and answers the bound in force before, in milliseconds.
const boundPlanHolderLockWait = `select setting, pg_catalog.set_config('lock_timeout',
		case when setting::bigint = 0 or setting::bigint > $1::bigint then $1::bigint::text else setting end, true)
	from pg_catalog.pg_settings where name = 'lock_timeout'`

const restorePlanHolderLockWait = `select pg_catalog.set_config('lock_timeout', $1, true)`

// lockPlanHolderIssue takes the owner lock of the plan holder's issue, waiting up to
// planHolderIssueLockWait, and answers false where the wait reached that bound. Postgres has then
// ended the transaction, so the caller refuses the write. Otherwise the transaction's own
// lock_timeout holds again.
func lockPlanHolderIssue(ctx context.Context, tx pgx.Tx, teamIssue string) (bool, error) {
	var before, bounded string
	if err := tx.QueryRow(ctx, boundPlanHolderLockWait, planHolderIssueLockWait.Milliseconds()).Scan(&before, &bounded); err != nil {
		return false, fmt.Errorf("bound the wait for the plan holder's issue: %w", err)
	}
	err := store.LockOwners(ctx, tx, store.IssueOwner(teamIssue))
	if store.ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if _, err := tx.Exec(ctx, restorePlanHolderLockWait, before); err != nil {
		return false, fmt.Errorf("restore lock_timeout after the wait for the plan holder's issue: %w", err)
	}
	return true, nil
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
	issue := *artifact.IssueKey
	held, err := ReadTaskPlanHolder(ctx, tx, issue)
	if err != nil || held.TeamIssue == issue {
		return err
	}
	return store.LockOwners(ctx, tx, store.IssueOwner(issue), store.IssueOwner(held.TeamIssue))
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
	if !managed {
		return err
	}
	issue := *artifact.IssueKey
	if err == nil {
		held, readErr := ReadTaskPlanHolder(ctx, tx, issue)
		if readErr != nil {
			return readErr
		}
		if held.TeamIssue != issue {
			locked, lockErr := lockPlanHolderIssue(ctx, tx, held.TeamIssue)
			if lockErr != nil {
				return lockErr
			}
			if !locked {
				return Errorf(apicode.StateStale, "the plan holder's issue is changing")
			}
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

// PlanDocumentWriteText says, for a v1 route description, which writer RequirePlanDocumentWrite
// admits to a managed plan document, then PlanDocumentChecksText. write names the route's write,
// such as "An edit of", and opens the text.
func PlanDocumentWriteText(write string) string {
	return write + " the plan document of an issue that has a plan task needs the plan holder's current architect, " +
		"on its own proven session in the holding team's project. The plan document is the document in the plan role, " +
		"or the document of the issue's newest plan. " + PlanDocumentChecksText
}

// PlanDocumentChecksText gives, in RequireTaskPlanSelection's order, the codes a v1 write to a
// managed plan document gets (RequirePlanDocumentWrite renders RUN_REPORT_CONFLICT as STATE_STALE
// and RUN_REPORT_FORBIDDEN as ROLE_HOLDER_FORBIDDEN on v1).
const PlanDocumentChecksText = "After checking project scope, Dispatch checks plan authority as follows. " +
	"A plan task with no current holder is 409 STATE_STALE. An inactive holding issue, or a team run of another issue " +
	"that no longer holds a current grant for the plan task of its own issue, is 403 ROLE_HOLDER_FORBIDDEN. A holding " +
	"issue with no proven current architect is also 403 ROLE_HOLDER_FORBIDDEN. After those checks pass, a team grant " +
	"at another attempt than the one the plan task's grant recorded is 409 STATE_STALE. Last, a writer other than " +
	"that architect is 403 ROLE_HOLDER_FORBIDDEN."

// PlanHolderLockText says, for a v1 route description, how a plan-document write answers when it
// cannot take the owner lock of the plan holder's issue within planHolderIssueLockWait.
const PlanHolderLockText = "If another issue's team holds the plan task and the write cannot lock that issue in time, " +
	"the write is 409 STATE_STALE and writes nothing: send it again."
