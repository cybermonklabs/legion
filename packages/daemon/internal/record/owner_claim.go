package record

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/plan"
)

// OwnerClaim is the claim of the owner of task, a task of run, the plan of an issue's run at its
// generation, nil where the run has no plan rows: the one answer to who owns a task, which each
// reader of the owner's claim reads through (RunOwnerClaim, and the api's claimOwed). architect is
// the end of the reader's own owner walk from the issue (OwningArchitect, OwnerWalk.Architect):
// the issue's own architect while its claim holds its role, else the nearest one above it that
// does, else the tree root's. That claim owns each task of the top level, and the run of an issue
// with no plan rows, which walks the default steps, so it is the answer for both, as given.
//
// The owner of a part of task P is the sub-owner of P, the agent of its own that P's `owner` names
// (dispatch://INFRA-6501/spec R4, R5): the claim of plan.SubOwnerAgent(P) on run's issue, in
// architect's project (claim.Token.Project), since every claim of one daemon is of one project
// whichever issue of the tree the walk ended at. A part of a part is a part of the part it stands
// under (plan.Places), so its owner is that part's sub-owner. An architect that names no project,
// and a task that run does not hold, are errors, naming the task. A reader passes the answer's
// error on, so the write or the read that asked fails rather than tell the architect what is the
// sub-owner's.
func OwnerClaim(architect claim.Token, run *StoredPlan, task string) (claim.Token, error) {
	if run == nil {
		return architect, nil
	}
	held, ok := run.TaskOf(task)
	if !ok {
		return "", fmt.Errorf("the owner of task %s of %s at generation %d: the plan holds no such task", task, run.Version.Issue,
			run.Version.Generation)
	}
	if held.PartOf == "" {
		return architect, nil
	}
	project, ok := architect.Project()
	if !ok {
		return "", fmt.Errorf("the owner of the part %s of task %s of %s at generation %d: the architect %s names no project of a claim",
			task, held.PartOf, run.Version.Issue, run.Version.Generation, architect)
	}
	owner, err := claim.AgentToken(project, run.Version.Issue, plan.SubOwnerAgent(held.PartOf))
	if err != nil {
		return "", fmt.Errorf("the owner of the part %s of task %s of %s at generation %d: %w", task, held.PartOf,
			run.Version.Issue, run.Version.Generation, err)
	}
	return owner, nil
}

// RunOwnerClaim is OwnerClaim for task, the task of issue's run its reader acts for, over the plan
// of issue at its generation, read in tx: architect for a task of the top level and for every task
// of a run with no plan rows, the sub-owner of P for a part of P, and an error naming a task the
// plan does not hold. task "" is a reader that acts for no one task, such as a pull request that is
// no one task's or a worker whose agent runs no step of the run: its owner is architect, the owner
// of the top level, whatever the plan's count of tasks, so the plan is not read. architect is the
// end of the reader's owner walk, as OwnerClaim takes it.
func RunOwnerClaim(ctx context.Context, store Store, tx pgx.Tx, issue Issue, architect claim.Token, task string) (claim.Token, error) {
	if task == "" {
		return architect, nil
	}
	run, err := store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return "", err
	}
	return OwnerClaim(architect, run, task)
}
