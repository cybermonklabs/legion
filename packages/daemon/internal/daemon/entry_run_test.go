package daemon

import (
	"context"
	"fmt"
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

// keyedRun records the run of role's step of issue under token, the claim of the keyed agent that
// works it, with entry, in a transaction of its own, and answers it: the place of role's step on
// the line of issue's one task where that task stands (record.RunPlaceAt), its open run ended and a
// run of token's started there, open where the task stands at that place, as the entry into the
// step opens it, and ended where the task stands past it, as the move off the step leaves it. A
// phase worker's entry and its worker are its run's (record.Run.Entry, record.Run.Claim), and no
// phases row names either, so a key's agent that works the steps of two roles is recorded by the
// runs of both steps under its one claim. A place past the task's is refused: no step there ran.
func keyedRun(t *testing.T, pool store.TxPool, records record.Store, issue string, role claim.Role, token claim.Token, entry int64) record.Run {
	t.Helper()
	var run record.Run
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		held, err := records.Issue(ctx, tx, issue)
		if err != nil || held == nil {
			return fmt.Errorf("the store holds %s %t: %v", issue, held != nil, err)
		}
		stored, err := records.Plan(ctx, tx, issue, held.Generation)
		if err != nil {
			return err
		}
		if stored == nil || len(stored.Tasks) != 1 {
			return fmt.Errorf("%s holds no plan of one task at generation %d", issue, held.Generation)
		}
		task := stored.Tasks[0]
		merging, merges := stored.MergingTask()
		place, placed := record.RunPlaceAt(role, task.Task, task.Place, stored.Steps[task.Task], merges && merging == task.Task,
			record.StandsAtOf(held.Phase, held.Hold))
		switch {
		case !placed:
			return fmt.Errorf("task %s of %s gives the %s no step", task.Task, issue, role)
		case place.TaskPlace().Rank() > task.Place.Rank():
			return fmt.Errorf("the %s's step of task %s stands past the place %+v the task stands at", role, task.Task, task.Place)
		}
		latest, ran, err := records.LatestRun(ctx, tx, issue, place)
		if err != nil {
			return err
		}
		if ran && latest.Mark == record.RunOpen {
			if _, _, err := records.EndRun(ctx, tx, latest.Ref, ""); err != nil {
				return err
			}
		}
		at := time.Now().UTC()
		run, err = records.StartRun(ctx, tx, task.ID, place.TaskPlace(), record.RunStart{Claim: token, StartedAt: at,
			Entry: record.RunEntry{Entry: entry}, Record: func(ref record.StepRef) record.StepRecord {
				return record.StepRecord{ID: workflow.StepID(issue, held.Generation, place, ref.Starts()), Task: place.Task, Step: place.Place,
					Kind: place.Kind, Role: string(role), Agent: string(token), Generation: held.Generation, StartedAt: &at}
			}})
		if err != nil || place == task.Place.StepPlace(task.Task) {
			return err
		}
		run, _, err = records.EndRun(ctx, tx, run.Ref, "")
		return err
	}); err != nil {
		t.Fatalf("record the %s's run of %s under %s: %v", role, issue, token, err)
	}
	return run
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
	return record.RoleRowNow(rows, runs, issue, role), runs, nil
}

// seedRunningPlan replaces the generation's fixture plan and its runs, then starts each running
// or held task on the claim workers names for it, else on the claim its start chooses
// (record.StepRunClaim), raising the task's entry in entries. A phases row alone does not identify
// a step's worker or raise its entry: the production entry writes those facts on the run it
// starts, and every reader after the start takes the worker from the claim the run stores.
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
