package api

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

//nolint:paralleltest // each waiter runs under a 200 ms session default.
func TestMovedAdvisoryLocksSentRawAreCutAtTheRolesDefault(t *testing.T) {
	database := storetest.Open(t)
	storetest.SetRoleDefault(t, database, storetest.LockWaitRoleDefault)
	slow := storetest.Reopened(t, database, func(*pgxpool.Config) {})
	for _, row := range []struct {
		name       string
		hold, wait advisorystore.Take
	}{
		{"agent artifacts", advisorystore.LockAgentArtifacts("raw-control"), advisorystore.LockAgentArtifacts("raw-control")},
		{"going plan writes", advisorystore.LockGoingPlanWrites("raw-control"), advisorystore.LockGoingPlanWrites("raw-control")},
		{"project dependencies", advisorystore.LockProjectIssueDependencies("WAIT"), advisorystore.LockProjectIssueDependencies("WAIT")},
		{"deployment dependencies", advisorystore.LockDeploymentIssueDependencies(), advisorystore.LockDeploymentIssueDependencies()},
		{"delivery admission", advisorystore.LockDeliveryEvidence(advisorystore.Shared), advisorystore.LockDeliveryEvidence(advisorystore.Exclusive)},
		{"delivery writes", advisorystore.LockDeliveryEvidence(advisorystore.Exclusive), advisorystore.LockDeliveryEvidence(advisorystore.Shared)},
		{"external links", advisorystore.LockExternalLink("example/wait#7"), advisorystore.LockExternalLink("example/wait#7")},
		{"external create", advisorystore.LockExternalIssueCreation("example/wait#7"), advisorystore.LockExternalIssueCreation("example/wait#7")},
		{"proven sessions write", advisorystore.LockProvenSessions("WAIT", advisorystore.Exclusive), advisorystore.LockProvenSessions("WAIT", advisorystore.Exclusive)},
		{"proven sessions read", advisorystore.LockProvenSessions("WAIT", advisorystore.Exclusive), advisorystore.LockProvenSessions("WAIT", advisorystore.Shared)},
		{"session moves", advisorystore.LockSessionMoves("raw-control"), advisorystore.LockSessionMoves("raw-control")},
		{"spec terms", advisorystore.LockSpecTerms("WAIT-1"), advisorystore.LockSpecTerms("WAIT-1")},
		{"person marks write", advisorystore.LockPersonMarks("raw-control", advisorystore.Exclusive), advisorystore.LockPersonMarks("raw-control", advisorystore.Exclusive)},
		{"person marks read", advisorystore.LockPersonMarks("raw-control", advisorystore.Exclusive), advisorystore.LockPersonMarks("raw-control", advisorystore.Shared)},
		{"pull request bindings", advisorystore.LockPullRequestLinkReadPairs([]string{"example/wait"}, []int{7}), advisorystore.LockPullRequestLinkReadPairs([]string{"example/wait"}, []int{7})},
		{"owner write batch", advisorystore.OwnerWrite("issue:WAIT-1"), advisorystore.OwnerWrite("issue:WAIT-1")},
		{"owner array write", advisorystore.OwnerLocks(advisorystore.Exclusive, []string{"issue:WAIT-1"}), advisorystore.OwnerLocks(advisorystore.Exclusive, []string{"issue:WAIT-1"})},
		{"owner array read", advisorystore.OwnerLocks(advisorystore.Exclusive, []string{"issue:WAIT-1"}), advisorystore.OwnerLocks(advisorystore.Shared, []string{"issue:WAIT-1"})},
		{"machine login approvals", advisorystore.LockMachineLoginApprovals("raw-control", advisorystore.Exclusive), advisorystore.LockMachineLoginApprovals("raw-control", advisorystore.Exclusive)},
		{"snippet publication", advisorystore.LockGitHubSnippetCache(), advisorystore.LockGitHubSnippetCache()},
		{"search items", advisorystore.LockSearchItems(), advisorystore.LockSearchItems()},
		{"checked repository deploys", advisorystore.LockDeployProgramSet("example/wait", advisorystore.Shared), advisorystore.LockDeployProgramSet("example/wait", advisorystore.Exclusive)},
		{"checked program deploys", advisorystore.LockDeployProgram("example/wait", "renderer", advisorystore.Exclusive), advisorystore.LockDeployProgram("example/wait", "renderer", advisorystore.Shared)},
	} {
		t.Run(row.name, func(t *testing.T) {
			holder, err := slow.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = holder.Rollback(context.Background()) }()
			holdSQL, holdArgs := row.hold.Fragment()
			if _, err := holder.Exec(t.Context(), holdSQL, holdArgs...); err != nil {
				t.Fatal(err)
			}
			waiter, err := slow.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = waiter.Rollback(context.Background()) }()
			waitSQL, waitArgs := row.wait.Fragment()
			_, err = waiter.Exec(t.Context(), waitSQL, waitArgs...)
			var canceled *pgconn.PgError
			if !errors.As(err, &canceled) || canceled.Code != "57014" {
				t.Fatalf("raw take: %v, want SQLSTATE 57014", err)
			}
			t.Logf("raw take failed with SQLSTATE %s", canceled.Code)
		})
	}
}
