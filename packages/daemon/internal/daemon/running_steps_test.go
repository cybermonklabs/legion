package daemon

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

// The pod start gate puts the worker of an issue's first step that takes work first among the
// starts no request raised (supervise.Deps.PhaseRole, workflowRuntime.phaseRole), read with the
// issue from its running steps: the implementer of an issue at implementing and the tester of one
// at testing; at step the role of the running step, which the phase alone does not name, the
// checker with the task of `implementer checker` at step 2 (seedCheckerStep); and no role for an
// issue the architect works (admitted, accepting), which has no step that takes work, so the
// gate's order falls back to claim.Roles there.
func TestPhaseRoleAnswersTheRoleOfTheRunningStep(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	for _, tc := range []struct {
		name  string
		phase phase.Phase
		want  claim.Role
	}{
		{"implementing", phase.Implementing, claim.RoleImplementer},
		{"testing", phase.Testing, claim.RoleTester},
		{"the task at the checker's step 2", phase.Step, stepChecker},
		{"admitted, the architect's", phase.Admitted, ""},
		{"accepting, the architect's", phase.Accepting, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			putOutboxIssue(t, pool, records, record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Project: "LEGION", Tree: key, Title: "Workflow", Phase: tc.phase, Generation: 2, Status: "in_progress", Rank: "U", LastDispatchSeq: 1})
			if tc.phase == phase.Step {
				seedCheckerStep(t, pool, records, key, 2)
			}
			got, err := (&workflowRuntime{pool: pool, records: records}).phaseRole(context.Background(), key)
			if err != nil {
				t.Fatalf("phaseRole: %v", err)
			}
			if got != tc.want {
				t.Fatalf("phaseRole of %s at %s = %q, want %q, the worker of its first step that takes work", key, tc.phase, got, tc.want)
			}
		})
	}
}
