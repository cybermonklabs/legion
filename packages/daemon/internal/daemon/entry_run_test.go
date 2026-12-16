package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// seedEntryRun records entry, raised at raisedAt (now where it is zero), as the entry role of
// issue stands on, on the run whose start raised it (recordtest.SeedEntry), in a transaction of
// its own, and answers that run. A phase worker's entry is its run's: its phases row holds none
// (record.Store.PutPhase).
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

// roleEntryRun is the run whose start raised the entry role of issue stands on now
// (record.RoleEntryRun, over record.Store.EntryRuns), whatever its mark, and the zero Run where
// role's runs raised none: where a phase worker's entry, its task, the task it was given, the move
// that raised it and the moment it was raised are read (record.RunEntry, record.Run.StartedAt).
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

// restartRun ends run and starts its place under token, preserving its record under the new run's
// identity, with entry raised at at (now after the end where at is zero).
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

// roleRowNowTx reads issue's role row now and the entry runs that select it, in tx.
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

// seedRunningPlan replaces the generation's fixture plan and its runs, then starts each running
// or held task on the claim workers names for it, else on the claim its start chooses
// (record.StepRunClaim), raising the task's entry in entries. Each of tasks says where its task
// stands (State, Place, HoldReason): the version gives each task waiting at no act
// (record.Store.PutPlan), and the task's moves put it there (MoveTask, HoldTask), as the daemon's
// own writes do. A phases row alone does not identify a step's worker or raise its entry: the
// production entry writes those facts on the run it starts, and every reader after the start takes
// the worker from the claim the run stores.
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
	given := make([]record.PlanTask, len(tasks))
	for i, task := range tasks {
		given[i] = record.PlanTask{Issue: task.Issue, Generation: task.Generation, Task: task.Task, PlanVersion: task.PlanVersion,
			BlockText: task.BlockText, Needs: task.Needs, Merges: task.Merges, StepsByDefault: task.StepsByDefault, State: record.TaskWaiting}
	}
	if err := records.PutPlan(ctx, tx, version, given, steps); err != nil {
		return err
	}
	for _, task := range tasks {
		if task.State == record.TaskWaiting && task.Place == (record.TaskPlace{}) {
			continue
		}
		id, err := recordtest.TaskOf(ctx, tx, records, version.Issue, version.Generation, task.Task)
		if err != nil {
			return err
		}
		moved := task.State
		if moved == record.TaskHeld {
			moved = record.TaskRunning
		}
		if err := records.MoveTask(ctx, tx, id, task.Place, moved); err != nil {
			return err
		}
		if task.State == record.TaskHeld {
			if err := records.HoldTask(ctx, tx, id, task.HoldReason); err != nil {
				return err
			}
		}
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
