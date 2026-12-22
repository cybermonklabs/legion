package record

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/plan"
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
// that run ended or a newer generation started at the same place. A taskless check refuses
// ambiguous discovery. A missing run or another project's claim falls back to the role's own token
// (RunWorker). A key that records no steps (claim.IsIssueKey) has none (""). A legacy check with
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
	if p, ok := check.Worker.Project(); ok && p == projectToken {
		return check.Worker, nil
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
	return RunWorker(projectToken, issue, check.Role, run, found)
}

func (s *Postgres) ImplementationChangedBy(ctx context.Context, tx pgx.Tx, issue string, generation uint64, tasks []string, token claim.Token) (bool, error) {
	var changed bool
	query := `select exists (select 1 from step_starts r
		join plan_steps s on s.issue = r.issue and s.generation = r.generation and s.task = r.task and s.position = r.place
		where r.issue = $1 and r.generation = $2 and r.task = any($3) and r.claim = $4 and r.kind = 'step'
			and r.end_commit <> '' and r.end_commit <> r.start_commit and s.type = $5 and (r.role = '' or r.role = s.role))`
	if err := tx.QueryRow(ctx, query, issue, generation, tasks, string(token), plan.TypeImplementation).Scan(&changed); err != nil {
		return false, fmt.Errorf("read implementation work by %s of %s: %w", token, issue, err)
	}
	return changed, nil
}
