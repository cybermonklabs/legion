package record

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// CheckGeneration is the run check belongs to: its Generation, and where that is 0, its
// OpenedGeneration, the generation workflow's RepairOpenChecks gives an open check that has no
// Generation. It is 0 for a check that has neither.
func CheckGeneration(check ProductionCheck) uint64 {
	if check.Generation != 0 {
		return check.Generation
	}
	return check.OpenedGeneration
}

// CheckWorker is the claim of check's checking worker on issue, an issue of the Dispatch project
// project: the claim of the role's open or last run on check.Task at CheckGeneration, even after
// that run ended or a newer generation started at the same place. A step may have run on a claim
// whose own role cannot report this check. The role's own token is used instead of such a claim,
// a missing run or another project's claim. A taskless check refuses ambiguous discovery.
// A key that records no steps (claim.IsIssueKey) has no worker (""). A legacy check with
// neither generation keeps the open-run/own-token rule, but still respects a recorded task and
// refuses several matching open runs. The boot normally gives an open check its generation before
// reissuing its look (workflow's RepairOpenChecks). It is the one rule of which claim works a
// check's looks: the workflow's acts on a check read it (workflow's checkWorker), and so does the
// outbox's bound of a look a pause held (internal/daemon's lookBoundAfterPause).
func CheckWorker(ctx context.Context, store Store, tx pgx.Tx, issue, project string, check ProductionCheck) (claim.Token, error) {
	generation := CheckGeneration(check)
	if !claim.IsIssueKey(issue) {
		return "", nil
	}
	projectToken, err := claim.ProjectToken(project)
	if err != nil {
		return "", err
	}
	var run Run
	var found bool
	if generation == 0 {
		runs, err := store.OpenRuns(ctx, tx, []string{issue})
		if err != nil {
			return "", err
		}
		for _, candidate := range runs {
			if candidate.Role != check.Role || check.Task != "" && candidate.Ref.Task().String() != check.Task {
				continue
			}
			if found {
				return "", fmt.Errorf("read the checking run of %s's %s: two open runs match tasks %q and %q, so name the check's task and generation",
					issue, check.Role, run.Ref.Task().String(), candidate.Ref.Task().String())
			}
			run, found = candidate, true
		}
	} else {
		run, found, err = store.LastRunOfRole(ctx, tx, issue, generation, check.Task, check.Role)
	}
	if err != nil {
		return "", err
	}
	own, err := claim.NewToken(projectToken, issue, check.Role)
	if err != nil || !found {
		return own, err
	}
	worker, ours := run.ClaimOf(projectToken)
	if !ours || worker == own {
		return own, nil
	}
	claims, err := store.RoleClaims(ctx, tx, []claim.Token{worker})
	if err != nil {
		return "", err
	}
	// An absent claim can be created with the check's role. An existing claim issues
	// report grants for its own role, not the role of the step it ran.
	if held := claims[worker]; held == nil || held.Role == check.Role {
		return worker, nil
	}
	return own, nil
}
