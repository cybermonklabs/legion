package api

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// Each lock a request writer of this package takes waits for its holder past the role's default
// statement_timeout and gives its transaction back the bound in force before (store.ExecLockWait,
// and the owner lock's own, lockIssueOwners through store.LockOwnersAndRead): the write ahead
// holds it through its whole transaction (storetest.RequireLockWaitsPastTheRolesDefault). A
// shared wait waits behind an exclusive hold.
func TestTheRequestWritersLocksWaitPastTheRolesDefault(t *testing.T) {
	// Not parallel: RequireLockWaitsPastTheRolesDefault runs every statement under 200 ms.
	database := storetest.Open(t)
	const login = "marks@example.test"
	marks := func(mode personMarksLock) func(context.Context, pgx.Tx) error {
		return func(ctx context.Context, tx pgx.Tx) error { return lockPersonMarks(ctx, tx, login, mode) }
	}
	agentArtifacts := func(ctx context.Context, tx pgx.Tx) error { return lockAgentArtifacts(ctx, tx, "ses_lock_waits") }
	projectDependencies := func(ctx context.Context, tx pgx.Tx) error { return lockProjectIssueDependencies(ctx, tx, "WAIT") }
	rankAllocation := func(ctx context.Context, tx pgx.Tx) error { return lockProjectRankAllocation(ctx, tx, "WAIT") }
	specTerms := func(ctx context.Context, tx pgx.Tx) error { return lockSpecTerms(ctx, tx, "WAIT-1") }
	storetest.RequireLockWaitsPastTheRolesDefault(t, database, []storetest.LockWait{
		{Name: "a conversation's artifacts (lockAgentArtifacts)", Hold: agentArtifacts, Wait: agentArtifacts},
		{Name: "a project's issue dependencies (lockProjectIssueDependencies)", Hold: projectDependencies, Wait: projectDependencies},
		{Name: "the deployment's issue dependencies (lockDeploymentIssueDependencies)", Hold: lockDeploymentIssueDependencies, Wait: lockDeploymentIssueDependencies},
		{Name: "a project's rank allocation (lockProjectRankAllocation)", Hold: rankAllocation, Wait: rankAllocation},
		{Name: "a root's spec terms (lockSpecTerms)", Hold: specTerms, Wait: specTerms},
		{Name: "a person's marks, exclusive (lockPersonMarks)", Hold: marks(marksAlone), Wait: marks(marksAlone)},
		{Name: "a person's marks, shared beside the Inbox (lockPersonMarks)", Hold: marks(marksAlone), Wait: marks(marksBesideTheInbox)},
		{
			Name: "an issue's owner and the issues a PATCH names (lockIssueOwners)",
			Hold: func(ctx context.Context, tx pgx.Tx) error {
				return store.LockOwner(ctx, tx, store.IssueOwner("WAIT-2"))
			},
			Wait: func(ctx context.Context, tx pgx.Tx) error {
				_, err := lockIssueOwners(ctx, tx, "WAIT-1", "WAIT-2")
				return err
			},
		},
	})
}
