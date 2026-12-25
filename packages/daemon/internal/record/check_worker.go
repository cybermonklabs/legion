package record

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

func CheckGeneration(check ProductionCheck) uint64 {
	if check.Generation != 0 {
		return check.Generation
	}
	return check.OpenedGeneration
}

// FreshWorkerSlot is the slot of a merge check when none of its task's runs can supply the worker.
func (c ProductionCheck) FreshWorkerSlot() claim.Agent {
	if c.Task == "" || c.MergeSHA == "" || c.Generation == 0 || c.OpenedGeneration == 0 || c.OpenedAt.IsZero() {
		return ""
	}
	return claim.Agent("production-" + c.ID())
}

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
	if err != nil {
		return "", err
	}
	if worker, ours := run.ClaimOf(projectToken); found && ours {
		if worker == own {
			return worker, nil
		}
		claims, err := store.RoleClaims(ctx, tx, []claim.Token{worker})
		if err != nil {
			return "", err
		}
		if held := claims[worker]; held == nil || held.Role == check.Role {
			return worker, nil
		}
	}
	if slot := check.FreshWorkerSlot(); slot != "" {
		return claim.AgentToken(projectToken, issue, slot)
	}
	return own, nil
}
