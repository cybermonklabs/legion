package workflow

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// TestingStepOfPullRequest is the phase pr's task stands in and whether that task stands at a
// testing step, the tester's in testing or a plan role's step of the type testing
// (atPlanTestingStep), on the scope every handler of a fact of pr acts on (pullRequestIssueScope).
// A reader outside the workflow judges the testing move of pr on the task the core moves it on,
// which is the task that merges where no task holds pr's branch and the row of pr names none.
// A pull request whose issue the record does not hold stands nowhere, at no testing step.
func TestingStepOfPullRequest(ctx context.Context, store record.Store, tx pgx.Tx, pr record.PullRequest) (phase.Phase, bool, error) {
	s, ok, err := pullRequestIssueScope(ctx, store, tx, pr)
	if err != nil || !ok {
		return "", false, err
	}
	at := s.at()
	return at, at == phase.Testing || s.atPlanTestingStep(), nil
}

// atPlanTestingStep says whether s's task stands at step, at the step of a role the plan defines
// whose type is testing: the workflow core decides that step's move on the check states, as it
// decides the tester's in testing.
func (s TaskScope) atPlanTestingStep() bool {
	if s.at() != phase.Step {
		return false
	}
	step, ok := s.walk.stepAt(s.walk.Place)
	return ok && step.Type == plan.TypeTesting
}
