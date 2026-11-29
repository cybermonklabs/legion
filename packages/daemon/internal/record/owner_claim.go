package record

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// ErrPartOwnerUnnamed is OwnerClaim's refusal of a part: the owner of a part of task P is the
// sub-owner of P, the agent of its own that P's `owner` names (dispatch://INFRA-6501/spec R4, R5),
// and this release spells no claim token of such an agent, which needs the agent form of a claim
// token and the slug of a task (dispatch://INFRA-4113). So OwnerClaim answers no claim for a part,
// rather than the architect, which would hand the sub-owner's work to the issue's owner. No plan
// with a part passes register_plan in this release (plan.Supported), so no reader meets it.
var ErrPartOwnerUnnamed = errors.New("this release names no claim of a task's sub-owner")

// OwnerClaim is the claim of the owner of task, a task of run, the plan of an issue's run at its
// generation, nil where the run has no plan rows: the one answer to who owns a task, which each
// reader of the owner's claim reads through (RunOwnerClaim, and the api's claimOwed). architect is
// the end of the reader's own owner walk from the issue (OwningArchitect, OwnerWalk.Architect):
// the issue's own architect while its claim holds its role, else the nearest one above it that
// does, else the tree root's. That claim owns each task of the top level, and the run of an issue
// with no plan rows, which walks the default steps, so it is the answer for both, as given.
//
// The owner of a part of task P is the sub-owner of P, whose claim this release does not spell:
// OwnerClaim answers no claim and ErrPartOwnerUnnamed, naming the part and P. A task that run does
// not hold is an error too, naming it. A reader passes the answer's error on, so the write or the
// read that asked fails rather than tell the architect what is the sub-owner's.
func OwnerClaim(architect claim.Token, run *StoredPlan, task string) (claim.Token, error) {
	if run == nil {
		return architect, nil
	}
	for _, held := range run.Tasks {
		if held.Task != task {
			continue
		}
		if held.PartOf != "" {
			return "", fmt.Errorf("the owner of the part %s of task %s of %s at generation %d: %w", task, held.PartOf,
				run.Version.Issue, run.Version.Generation, ErrPartOwnerUnnamed)
		}
		return architect, nil
	}
	return "", fmt.Errorf("the owner of task %s of %s at generation %d: the plan holds no such task", task, run.Version.Issue,
		run.Version.Generation)
}

// RunOwnerClaim is OwnerClaim for the task issue's run is on: the plan of issue at its generation,
// read in tx, and the plan's one task (StoredPlan.Task), the task this release walks, or architect
// where the run has no plan rows. architect is the end of the reader's owner walk, as OwnerClaim
// takes it. A plan that holds more than one task, which a plan with a part does, is the error
// StoredPlan.Task answers.
func RunOwnerClaim(ctx context.Context, store Store, tx pgx.Tx, issue Issue, architect claim.Token) (claim.Token, error) {
	run, err := store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return "", err
	}
	if run == nil {
		return OwnerClaim(architect, nil, "")
	}
	task, err := run.Task()
	if err != nil {
		return "", err
	}
	return OwnerClaim(architect, run, task.Task)
}
