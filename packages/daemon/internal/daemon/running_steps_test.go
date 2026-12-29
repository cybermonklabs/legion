package daemon

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
)

func TestPhaseRoleAnswersTheRoleOfTheRunningStep(t *testing.T) {
	t.Parallel()
	const key = stepStartKey
	for _, tc := range []struct {
		name  string
		phase phase.Phase
		seed  func(t *testing.T, pool *store.Pool, records record.Store)
		want  claim.Role
	}{
		{"implementing", phase.Implementing, nil, claim.RoleImplementer},
		{"testing", phase.Testing, nil, claim.RoleTester},
		{"the task at the checker's step 2", phase.Step, func(t *testing.T, pool *store.Pool, records record.Store) {
			seedCheckerStep(t, pool, records, key, 2)
			putOutboxIssue(t, pool, records, record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Project: "LEGION", Tree: key, Title: "Workflow", Phase: phase.Step, Generation: 2, Status: "in_progress", Rank: "U", LastDispatchSeq: 1})
		}, stepChecker},
		{"the task of implementer checker linter at the linter's step 3", phase.Step, func(t *testing.T, pool *store.Pool, records record.Store) {
			seedStepStartPlan(t, pool, records, 3)
		}, stepStartLinter},
		{"admitted, the architect's", phase.Admitted, nil, ""},
		{"accepting, the architect's", phase.Accepting, nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			if tc.seed != nil {
				tc.seed(t, pool, records)
			} else {
				putOutboxIssue(t, pool, records, record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
					Project: "LEGION", Tree: key, Title: "Workflow", Phase: tc.phase, Generation: 2, Status: "in_progress", Rank: "U", LastDispatchSeq: 1})
			}
			got, err := (&workflowRuntime{pool: pool, records: records}).phaseRole(context.Background(), key)
			if err != nil {
				t.Fatalf("phaseRole: %v", err)
			}
			if got != tc.want {
				t.Fatalf("phaseRole of %s (%s) = %q, want %q, the worker of its first step that takes work", key, tc.name, got, tc.want)
			}
		})
	}
}
