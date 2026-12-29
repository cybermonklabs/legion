package api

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

func judgePlanDocumentWrite(ctx context.Context, q queryer, writer issueWriter, artifact model.Artifact) (*ruleAtCall, error) {
	protected, err := managedPlanDocument(ctx, q, artifact)
	if err != nil || !protected {
		return nil, err
	}
	issue := *artifact.IssueKey
	if err := requireTaskPlanWrite(ctx, q, writer, issue, artifact.Project, ""); err != nil {
		return nil, err
	}
	held, err := readTaskPlanHolder(ctx, q, issue)
	if err != nil || held.TeamIssue == issue {
		return nil, err
	}
	return ruleAtCallOf(apicode.StateStale,
		"a team of another issue holds the plan, and the write waits for the lock of that issue, which only the call itself takes"), nil
}

func judgePlanSuggestionRemoval(ctx context.Context, q queryer, writer issueWriter, artifact model.Artifact) (*ruleAtCall, error) {
	atCall, err := judgePlanDocumentWrite(ctx, q, writer, artifact)
	var refusal *apiError
	if !errors.As(err, &refusal) {
		return atCall, err
	}
	return ruleAtCallOf(refusal.code,
		"the live document says whether the suggestion inserts text, and only the plan's own writer takes such text out of a plan: "+refusal.message), nil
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
		held, readErr := readTaskPlanHolder(ctx, tx, issue)
		if readErr != nil {
			return readErr
		}
		if held.TeamIssue != issue {
			locked, lockErr := lockPlanHolderIssue(ctx, tx, held.TeamIssue)
			if lockErr != nil {
				return lockErr
			}
			if !locked {
				return errorf(apicode.StateStale, "the plan holder's issue is changing")
			}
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
