package workflow

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// RollbackPreflight checks retained attestation obligations and, after shutdown, all daemon leases.
func RollbackPreflight(ctx context.Context, pool store.TxPool, projects map[string]ghrepo.Renames, afterStop bool) (int, error) {
	if afterStop {
		_, err := store.ReadOnly(ctx, pool, "read writer leases before taking the delivery snapshot", func(ctx context.Context, tx pgx.Tx) (struct{}, error) {
			if err := requireRollbackPrimary(ctx, tx); err != nil {
				return struct{}{}, err
			}
			return struct{}{}, pg.RequireNoDaemonLeases(ctx, tx)
		})
		if err != nil {
			return 0, err
		}
	}
	var checked int
	err := store.TransactWith(ctx, pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		if err := requireRollbackPrimary(ctx, tx); err != nil {
			return err
		}
		var err error
		checked, err = checkRollbackDeliveries(ctx, tx, record.NewStore(), projects)
		return err
	})
	return checked, err
}

func requireRollbackPrimary(ctx context.Context, tx pgx.Tx) error {
	var standby bool
	if err := tx.QueryRow(ctx, `select pg_is_in_recovery()`).Scan(&standby); err != nil {
		return fmt.Errorf("identify the rollback database: %w", err)
	}
	if standby {
		return errors.New("read the primary PostgreSQL database before rollback")
	}
	return nil
}

func checkRollbackDeliveries(ctx context.Context, tx pgx.Tx, records record.Store, projects map[string]ghrepo.Renames) (int, error) {
	issues, err := records.Issues(ctx, tx)
	if err != nil {
		return 0, err
	}
	var checked int
	var problems []error
	for _, issue := range issues {
		if issue.Phase == phase.Done || !issue.Merge.Merged() {
			continue
		}
		plan, err := records.Plan(ctx, tx, issue.Key, issue.Generation)
		if err != nil {
			return checked, err
		}
		if plan == nil {
			run, err := records.RunRetro(ctx, tx, issue.Key, issue.Generation)
			if err != nil {
				return checked, err
			}
			if run != nil && run.TaskAttestations {
				problems = append(problems, fmt.Errorf("read %s's attesting delivery at generation %d: its plan is missing", issue.Key, issue.Generation))
			}
			continue
		}
		if !plan.TaskAttestations {
			continue
		}
		renames, ok := projects[issue.Project]
		if !ok {
			problems = append(problems, fmt.Errorf("read %s's attesting delivery: supply the configuration for project %s", issue.Key, issue.Project))
			continue
		}
		if len(plan.Tasks) == 0 {
			problems = append(problems, fmt.Errorf("read %s's attesting delivery at generation %d: its plan has no tasks", issue.Key, issue.Generation))
			continue
		}
		owed, err := independentPassesOwedForPlan(ctx, tx, records, issue, plan, renames)
		if err != nil {
			return checked, fmt.Errorf("read the independent passes of %s: %w", issue.Key, err)
		}
		checked++
		for _, requirement := range owed {
			problems = append(problems, fmt.Errorf("%s: task %s at head %q still owes an independent pass", issue.Key, requirement.Task, requirement.Head))
		}
	}
	return checked, errors.Join(problems...)
}
