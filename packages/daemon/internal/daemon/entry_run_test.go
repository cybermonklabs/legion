package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record/recordtest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
)

func seedEntryRun(t *testing.T, pool store.TxPool, issue string, role claim.Role, entry record.RunEntry, raisedAt time.Time) record.Run {
	t.Helper()
	var run record.Run
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		run, err = recordtest.SeedEntry(ctx, tx, record.NewStore(), issue, role, entry, raisedAt)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return run
}

func roleEntryRun(t *testing.T, pool store.TxPool, issue string, role claim.Role) record.Run {
	t.Helper()
	var run record.Run
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		runs, err := record.NewStore().EntryRuns(ctx, tx, []string{issue})
		run, _ = record.RoleEntryRun(runs, issue, role)
		return err
	}); err != nil {
		t.Fatalf("read the entry runs of %s: %v", issue, err)
	}
	return run
}

func restartRun(ctx context.Context, tx pgx.Tx, records record.Store, run record.Run, token claim.Token, entry record.RunEntry, at time.Time) (record.Run, error) {
	if _, _, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil {
		return record.Run{}, err
	}
	if at.IsZero() {
		at = time.Now().UTC()
	}
	return records.StartRun(ctx, tx, run.Ref.Task(), run.Ref.Place().TaskPlace(),
		record.RunStart{Claim: token, StartedAt: at, Entry: entry, Record: func(ref record.StepRef) record.StepRecord {
			kept := run.Kept
			kept.ID = workflow.StepID(ref.Issue(), ref.Generation(), ref.Place(), ref.Starts())
			kept.Agent, kept.StartedAt = string(token), &at
			return kept
		}})
}

func roleRowNowTx(ctx context.Context, tx pgx.Tx, records record.Store, issue string, role claim.Role) (record.PhaseRow, []record.Run, error) {
	rows, err := records.Phases(ctx, tx, issue)
	if err != nil {
		return record.PhaseRow{}, nil, err
	}
	runs, err := records.EntryRuns(ctx, tx, []string{issue})
	if err != nil {
		return record.PhaseRow{}, nil, err
	}
	return recordtest.RowNow(rows, runs, issue, role), runs, nil
}

func seedRunningPlan(ctx context.Context, tx pgx.Tx, records record.Store, version record.PlanVersion,
	tasks []record.PlanTask, steps []record.PlanStep, entries map[string]record.RunEntry, workers map[string]claim.Token,
) error {
	open, err := records.OpenRuns(ctx, tx, []string{version.Issue})
	if err != nil {
		return err
	}
	for _, run := range open {
		if run.Ref.Generation() == version.Generation {
			if _, _, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil {
				return err
			}
		}
	}
	if err := records.DeletePlan(ctx, tx, version.Issue, version.Generation); err != nil {
		return err
	}
	if err := records.PutPlan(ctx, tx, version, tasks, steps); err != nil {
		return err
	}
	stored, err := records.Plan(ctx, tx, version.Issue, version.Generation)
	if err != nil {
		return err
	}
	project, err := claim.ProjectToken(claim.ProjectOfKey(version.Issue))
	if err != nil {
		return err
	}
	for _, task := range stored.Tasks {
		if !task.State.RunningOrHeld() {
			continue
		}
		if _, err := records.AssignTaskBranch(ctx, tx, task.ID); err != nil {
			return err
		}
		step, _ := record.StepOfPlace(stored.Steps[task.Task], task.Place)
		role := record.PlaceRoleAt(stored.Steps[task.Task], task.Place)
		token := workers[task.Task]
		if token == "" {
			if token, err = record.StepRunClaim(project, task.Issue, role, step, true); err != nil {
				return err
			}
		}
		started := time.Now().UTC()
		if _, err := records.StartRun(ctx, tx, task.ID, task.Place,
			record.RunStart{Claim: token, StartedAt: started, Entry: entries[task.Task],
				Record: func(ref record.StepRef) record.StepRecord {
					return record.StepRecord{ID: workflow.StepID(task.Issue, task.Generation, ref.Place(), ref.Starts()),
						Task: task.Task, Step: task.Place.Position, Kind: task.Place.Kind, Role: string(role), Type: string(step.Type),
						Agent: string(token), Generation: task.Generation, StartedAt: &started}
				}}); err != nil {
			return err
		}
	}
	return nil
}
