package daemon

import (
	"context"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// The pod start gate puts the worker of an issue's first step that takes work first among the
// starts no request raised (supervise.Deps.PhaseRole, workflowRuntime.phaseRole), read with the
// issue from its running steps: the implementer of an issue at implementing and the tester of one
// at testing; at step the role of the running step, which the phase alone does not name, the
// checker with the task of `implementer checker` at step 2 (seedCheckerStep) and the linter with
// the task of `implementer checker linter` at step 3 (seedStepStartPlan, e-step 5a's plan); and
// no role for an issue the architect works (admitted, accepting), which has no step that takes
// work, so the gate's order falls back to claim.Roles there.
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
		}, stepChecker},
		{"the task of implementer checker linter at the linter's step 3", phase.Step, func(t *testing.T, pool *store.Pool, records record.Store) {
			seedStepStartPlan(t, pool, records, key, 2)
		}, stepStartLinter},
		{"admitted, the architect's", phase.Admitted, nil, ""},
		{"accepting, the architect's", phase.Accepting, nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			if tc.seed != nil {
				tc.seed(t, pool, records)
			} else if tc.phase == phase.Step {
				seedCheckerStep(t, pool, records, key, 2)
			}
			issue := record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Project: "LEGION", Tree: key, Title: "Workflow", Phase: tc.phase, Generation: 2, Status: "in_progress", Rank: "U", LastDispatchSeq: 1}
			putOutboxIssue(t, pool, records, issue)
			if tc.want == stepStartLinter {
				if err := moveStepStartTask(t, context.Background(), pool, records, issue, record.TaskPlace{Kind: record.PlaceStep, Position: 3}, stepStartLinter); err != nil {
					t.Fatalf("move task to step 3: %v", err)
				}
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
